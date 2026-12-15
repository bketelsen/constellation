package hub

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/internal/runnerproto"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

// How long a runner may take for its hello and for reading one message.
const (
	helloTimeout = 10 * time.Second
	writeTimeout = 10 * time.Second
)

// refusal ends a connection because of what the runner sent. The runner gets
// the text.
type refusal string

func (r refusal) Error() string { return string(r) }

// conn is the connection of a runner that has said hello.
type conn struct {
	Runner
	id    string
	slots int
	out   chan []byte
	ctx   context.Context
	end   context.CancelCauseFunc

	mu      sync.Mutex
	seen    time.Time            // when the last message came
	rejects map[string]time.Time // until when not to offer a task again
	v2      bool                 // may resend a still-leased offer after reconnect
}

func (h *Hub) serveRunner(w http.ResponseWriter, r *http.Request, token store.Token) {
	if !asksFor(r, runnerproto.Subprotocols) {
		http.Error(w, "this Hub speaks "+strings.Join(runnerproto.Subprotocols, ", "), http.StatusBadRequest)
		return
	}
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: runnerproto.Subprotocols})
	if err != nil {
		h.Logger.Warn("runner connection failed", "runner", token.Name, "error", err)
		return
	}
	ws.SetReadLimit(runnerproto.MaxMessageBytes)
	err = h.talk(r.Context(), ws, token, ws.Subprotocol() == runnerproto.SubprotocolV2)
	h.Logger.Info("runner disconnected", "runner", token.Name, "cause", err)
	var bad refusal
	switch {
	case errors.As(err, &bad):
		text := string(bad)
		if len(text) > 120 { // a close frame has room for 123 bytes
			text = strings.ToValidUTF8(text[:117], "") + "..."
		}
		err = ws.Close(websocket.StatusPolicyViolation, text)
	case errors.Is(err, auth.ErrUnauthenticated):
		err = ws.Close(websocket.StatusPolicyViolation, err.Error())
	default:
		err = ws.CloseNow()
	}
	if err != nil {
		h.Logger.Debug("close runner connection", "runner", token.Name, "error", err)
	}
}

func asksFor(r *http.Request, protocols []string) bool {
	for _, p := range strings.Split(strings.Join(r.Header.Values("Sec-WebSocket-Protocol"), ","), ",") {
		for _, protocol := range protocols {
			if strings.TrimSpace(p) == protocol {
				return true
			}
		}
	}
	return false
}

// talk serves one connection until it ends and returns why.
func (h *Hub) talk(ctx context.Context, ws *websocket.Conn, token store.Token, v2 bool) error {
	hello, err := h.readHello(ctx, ws, token.Name)
	if err != nil {
		return err
	}
	if string(hello.RunnerID) != token.ID {
		return refusal("hello: the token belongs to another runner id")
	}
	trust, err := h.Store.Greet(ctx, hello)
	if err != nil {
		return err
	}
	c := &conn{
		Runner: Runner{Name: token.Name, Trust: trust, Hello: *hello}, id: token.ID, slots: hello.Slots,
		out: make(chan []byte, 256), seen: h.Clock.Now(), rejects: map[string]time.Time{}, v2: v2,
	}
	if trust.MaxSlots > 0 {
		c.slots = min(c.slots, trust.MaxSlots)
	}
	c.ctx, c.end = context.WithCancelCause(ctx)
	defer c.end(nil)
	// Before anyone can offer a task, so it is the first message.
	if err := c.reply(runner.Welcome{Config: runner.Config{HeartbeatMs: int(h.Heartbeat.Milliseconds()), Slots: c.slots}}); err != nil {
		return err
	}
	if err := h.join(c); err != nil {
		return err
	}
	defer h.leave(c)
	go c.write(ws)
	// A v1 runner cannot ignore a repeated offer: it rejects the lease it
	// already runs, or starts a finished task again. Only v2 conns get resends.
	if c.v2 {
		if err := h.resendOffers(c); err != nil {
			return err
		}
	}
	h.Logger.Info("runner connected", "runner", c.Name, "version", hello.Version, "slots", c.slots)

	for {
		_, frame, err := ws.Read(c.ctx)
		if err != nil {
			if cause := context.Cause(c.ctx); cause != nil {
				return cause
			}
			return err
		}
		if err := auth.Active(c.ctx, h.Store, c.id); err != nil {
			return err
		}
		data, err := runnerproto.Decode(frame)
		if err != nil {
			return h.malformed(c.Name, err)
		}
		c.mu.Lock()
		c.seen = h.Clock.Now()
		c.mu.Unlock()
		if err := h.handle(c.ctx, c, data); err != nil {
			return err
		}
	}
}

// resendOffers sends again every offer that this runner's connection did not
// accept before it dropped. A duplicate offer for the same lease is harmless:
// the runner recognizes the lease id.
func (h *Hub) resendOffers(c *conn) error {
	h.offerMu.Lock()
	defer h.offerMu.Unlock()
	offers, err := h.Store.Offers(c.ctx, c.id, h.Clock.Now())
	if err != nil {
		return err
	}
	for _, offer := range offers {
		if !c.offer(offer) {
			return nil
		}
		h.Logger.Info("lease offer sent again", "task", offer.TaskID, "lease", offer.LeaseID, "runner", c.Name)
	}
	return nil
}

// malformed logs why the schema refuses a message. The reason is too long for
// the runner, which gets a short refusal.
func (h *Hub) malformed(name string, err error) error {
	text := err.Error()
	h.Logger.Warn("malformed message refused", "runner", name, "error", text[:min(len(text), 8000)])
	return refusal("a message does not match the schema; see the Hub's log")
}

func (h *Hub) readHello(ctx context.Context, ws *websocket.Conn, name string) (*runner.Hello, error) {
	ctx, cancel := context.WithTimeout(ctx, helloTimeout)
	defer cancel()
	_, frame, err := ws.Read(ctx)
	if err != nil {
		return nil, err
	}
	data, err := runnerproto.Decode(frame)
	if err != nil {
		return nil, h.malformed(name, err)
	}
	hello, ok := data.(*runner.Hello)
	if !ok {
		return nil, refusal("the first message must be hello")
	}
	return hello, nil
}

// join makes the connection the runner's only one. An older one is dead or
// about to be: the runner would not have dialled again.
func (h *Hub) join(c *conn) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.conns == nil {
		return errors.New("the Hub is stopping")
	}
	if old := h.conns[c.id]; old != nil {
		old.end(errors.New("replaced by a new connection"))
	}
	h.conns[c.id] = c
	h.poke()
	return nil
}

func (h *Hub) leave(c *conn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.conns[c.id] == c {
		delete(h.conns, c.id)
	}
	h.poke()
}

// handle does what one message asks. An error ends the connection.
func (h *Hub) handle(ctx context.Context, c *conn, data any) error {
	until := h.Clock.Now().Add(h.ttl)
	switch m := data.(type) {
	case *runner.Heartbeat:
		lost, cancelling, err := h.Store.Heartbeat(ctx, c.id, m.Leases, until)
		for _, id := range lost {
			err = errors.Join(err, c.reply(runner.LeaseLost{LeaseID: id}))
		}
		for _, id := range cancelling {
			err = errors.Join(err, c.reply(runner.TaskCancel{LeaseID: id}))
		}
		return err
	case *runner.LeaseAccept:
		cancelling, err := h.Store.Accept(ctx, c.id, string(m.LeaseID), until)
		if err == nil && cancelling {
			return c.reply(runner.TaskCancel{LeaseID: m.LeaseID})
		}
		return h.lost(c, m.LeaseID, err)
	case *runner.LeaseReject:
		defer h.poke()
		taskID, err := h.Store.Reject(ctx, c.id, string(m.LeaseID), m.Reason)
		if err == nil {
			h.Logger.Info("offer rejected", "task", taskID, "runner", c.Name, "reason", m.Reason)
			c.mu.Lock()
			c.rejects[taskID] = until
			c.mu.Unlock()
		}
		return h.lost(c, m.LeaseID, err)
	case *runner.TaskEvent:
		err := h.Store.AppendTaskEvent(ctx, c.id, string(m.LeaseID), &m.Event)
		if err == nil {
			return c.reply(runner.EventAck{LeaseID: m.LeaseID, Seq: m.Event.Seq})
		}
		if errors.Is(err, store.ErrBadEvent) {
			return refusal(err.Error())
		}
		return h.lost(c, m.LeaseID, err)
	case *runner.ToolCall:
		// No plugin has a tool yet; the plugin host brings them.
		if err := h.Store.CheckLease(ctx, c.id, string(m.LeaseID)); err != nil {
			return h.lost(c, m.LeaseID, err)
		}
		return c.reply(runner.ToolResult{CallID: m.CallID, IsError: true, Output: fmt.Sprintf("the Hub has no tool %q", m.Name)})
	case *runner.TaskDone:
		defer h.poke()
		err := h.Store.Finish(ctx, c.id, m)
		if err == nil {
			h.Logger.Info("task ended", "lease", m.LeaseID, "runner", c.Name, "status", m.Status)
			return c.reply(runner.TaskAck{LeaseID: m.LeaseID})
		}
		return h.lost(c, m.LeaseID, err)
	}
	return refusal(fmt.Sprintf("the Hub does not take %T here", data))
}

// lost tells the runner about a lease that it no longer holds and passes every
// other error on.
func (h *Hub) lost(c *conn, id events.Ulid, err error) error {
	if !errors.Is(err, store.ErrLeaseLost) {
		return err
	}
	h.Logger.Warn("message for a lost lease refused", "lease", id, "runner", c.Name)
	return c.reply(runner.LeaseLost{LeaseID: id})
}

// reply queues a message for the runner and waits for room.
func (c *conn) reply(data any) error {
	frame, err := runnerproto.Encode(data)
	if err != nil {
		return err
	}
	select {
	case c.out <- frame:
		return nil
	case <-c.ctx.Done():
		return context.Cause(c.ctx)
	}
}

// offer queues a message without waiting, so one slow runner cannot hold up the
// scheduler. A runner with a full queue is disconnected.
func (c *conn) offer(data any) bool {
	frame, err := runnerproto.Encode(data)
	if err != nil {
		c.end(err)
	}
	if c.ctx.Err() != nil {
		return false
	}
	select {
	case c.out <- frame:
		return true
	default:
		c.end(errors.New("the runner reads too slowly"))
		return false
	}
}

func (c *conn) write(ws *websocket.Conn) {
	for {
		select {
		case <-c.ctx.Done():
			return
		case frame := <-c.out:
			if c.ctx.Err() != nil {
				return
			}
			// Not cancelled with c.ctx: that would close the socket before the
			// runner can read why the Hub refuses it.
			ctx, cancel := context.WithTimeout(context.WithoutCancel(c.ctx), writeTimeout)
			err := ws.Write(ctx, websocket.MessageText, frame)
			cancel()
			if err != nil {
				c.end(err)
				return
			}
		}
	}
}

func (c *conn) lastSeen() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.seen
}

// rejected returns until when the runner must not get the task again, zero when
// it may.
func (c *conn) rejected(taskID string) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.rejects[taskID]
}

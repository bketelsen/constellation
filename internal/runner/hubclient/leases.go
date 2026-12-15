package hubclient

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/coder/websocket"
	"github.com/oklog/ulid/v2"

	"github.com/bketelsen/constellation/internal/runnerproto"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

// read takes the Hub's messages until the connection ends. Tasks get runCtx,
// because they outlive the connection.
func (c *Client) read(runCtx, connCtx context.Context, ws *websocket.Conn) error {
	for {
		data, err := receive(connCtx, ws)
		if err != nil {
			return err
		}
		c.mu.Lock()
		switch m := data.(type) {
		case *runner.LeaseOffer:
			c.take(runCtx, m)
		case *runner.EventAck:
			if l := c.find(m.LeaseID); l != nil {
				l.events = slices.DeleteFunc(l.events, func(f frame) bool { return f.seq <= m.Seq })
			}
		case *runner.TaskAck:
			c.drop(m.LeaseID, nil)
		case *runner.LeaseLost:
			c.cfg.Logger.Warn("lease lost", "lease", m.LeaseID)
			c.drop(m.LeaseID, ErrLeaseLost)
		case *runner.TaskCancel:
			if l := c.find(m.LeaseID); l != nil {
				l.cancel(ErrCancelled)
			}
		case *runner.ToolResult: // nothing calls a Hub tool yet
		default:
			err = permanent{fmt.Errorf("unexpected %T from the Hub", data)}
		}
		c.mu.Unlock()
		if err != nil {
			return err
		}
	}
}

func (c *Client) find(id events.Ulid) *lease {
	for _, l := range c.leases {
		if l.LeaseID == string(id) {
			return l
		}
	}
	return nil
}

// drop forgets a lease. cause ends its task if that still runs.
func (c *Client) drop(id events.Ulid, cause error) {
	if l := c.find(id); l != nil {
		l.lost = true
		l.cancel(cause)
		c.leases = slices.DeleteFunc(c.leases, func(other *lease) bool { return other == l })
	}
}

// take starts an offered task. It rejects one that has to wait for a task here
// to stop: when the Hub ends a lease, that task may run on for a moment.
func (c *Client) take(ctx context.Context, offer *runner.LeaseOffer) {
	defer c.poke()
	reason := ""
	if c.running[string(offer.TaskID)] {
		reason = "an earlier attempt is still stopping"
	} else if len(c.running) >= c.cfg.Hello.Slots {
		reason = "no free slot"
	}
	if reason != "" {
		c.rejects = append(c.rejects, runner.LeaseReject{LeaseID: offer.LeaseID, Reason: reason})
		return
	}
	l := &lease{seq: offer.LastSeq, Task: Task{
		ID: string(offer.TaskID), LeaseID: string(offer.LeaseID), Attempt: offer.Attempt, Spec: offer.Spec}}
	taskCtx, cancel := context.WithCancelCause(ctx)
	l.cancel = cancel
	c.leases = append(c.leases, l)
	c.running[l.ID] = true
	c.tasks.Add(1)
	go func() {
		defer c.tasks.Done()
		defer cancel(nil)
		result, err := c.cfg.Executor.Execute(taskCtx, l.Task, func(b events.Body) error { return c.emit(l, b) })
		if err != nil {
			result = Result{Status: runner.TaskDoneStatusFailed, Summary: err.Error()}
			if errors.Is(context.Cause(taskCtx), ErrCancelled) {
				result.Status = runner.TaskDoneStatusCancelled
			}
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		defer c.poke()
		delete(c.running, l.ID)
		// A task that the runner's own stop cut short has no result. The Hub
		// gives it to another runner when the lease ends.
		if ctx.Err() == nil {
			l.done = encodeDone(offer.LeaseID, result)
		}
	}()
}

// encodeDone falls back to a failed result that says why the real one cannot be
// sent, so that the task ends in any case.
func encodeDone(id events.Ulid, r Result) []byte {
	if r.Artifacts == nil {
		r.Artifacts = []string{}
	}
	raw, err := runnerproto.Encode(runner.TaskDone{LeaseID: id, Status: r.Status, Summary: r.Summary, Artifacts: r.Artifacts})
	if err != nil {
		why := err.Error()
		raw, _ = runnerproto.Encode(runner.TaskDone{LeaseID: id, Status: runner.TaskDoneStatusFailed, //nolint:errcheck // always valid
			Summary: "the result cannot be sent: " + why[:min(len(why), 1000)], Artifacts: []string{}})
	}
	return raw
}

func (c *Client) emit(l *lease, b events.Body) error {
	if b.Type == events.EventTypeTaskState {
		return errors.New("only the Hub reports a task's state") // it would end the connection
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if l.lost || l.done != nil {
		return ErrLeaseLost
	}
	raw, err := runnerproto.Encode(runner.TaskEvent{LeaseID: events.Ulid(l.LeaseID), Event: events.Event{
		ID: events.Ulid(ulid.Make().String()), Seq: l.seq + 1, Stream: "task/" + l.ID, TS: b.TS, Type: b.Type, Data: b.Data}})
	if err != nil {
		return err
	}
	l.seq++
	l.events = append(l.events, frame{l.seq, raw})
	c.poke()
	return nil
}

func (c *Client) poke() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// write sends whatever the Hub does not have yet, and the heartbeats.
func (c *Client) write(ctx context.Context, ws *websocket.Conn, every time.Duration) error {
	send := func(raw []byte) error {
		ctx, cancel := context.WithTimeout(ctx, ioTimeout)
		defer cancel()
		return ws.Write(ctx, websocket.MessageText, raw)
	}
	beat := c.cfg.Clock.Now() // at once: a lease may be close to its end
	for {
		// Asked before each message: a long backlog must not delay a heartbeat.
		if now := c.cfg.Clock.Now(); !now.Before(beat) {
			raw, err := runnerproto.Encode(c.heartbeat())
			if err != nil {
				return permanent{err}
			}
			if err := send(raw); err != nil {
				return err
			}
			// The answer shows that the Hub is still there.
			pingCtx, cancel := context.WithTimeout(ctx, ioTimeout)
			err = ws.Ping(pingCtx)
			cancel()
			if err != nil {
				return err
			}
			beat = now.Add(every)
		}
		raw, err := c.next()
		if err != nil {
			return permanent{err}
		}
		if raw != nil {
			if err := send(raw); err != nil {
				return err
			}
			continue
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-c.wake:
		case <-c.cfg.Clock.At(beat):
		}
	}
}

func (c *Client) heartbeat() runner.Heartbeat {
	c.mu.Lock()
	defer c.mu.Unlock()
	beat := runner.Heartbeat{Leases: []events.Ulid{}}
	for _, l := range c.leases {
		beat.Leases = append(beat.Leases, events.Ulid(l.LeaseID))
	}
	return beat
}

// next returns the next message to send and marks it as sent, nil when there is
// none: for each lease lease.accept, its events in order and then task.done.
func (c *Client) next() ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.rejects) > 0 {
		reject := c.rejects[0]
		c.rejects = c.rejects[1:]
		return runnerproto.Encode(reject)
	}
	for _, l := range c.leases {
		if !l.sentAccept {
			l.sentAccept = true
			return runnerproto.Encode(runner.LeaseAccept{LeaseID: events.Ulid(l.LeaseID)})
		}
		if n := len(l.events); n > 0 && l.events[n-1].seq > l.sentSeq {
			f := l.events[max(0, l.sentSeq+1-l.events[0].seq)] // the seqs have no gaps
			l.sentSeq = f.seq
			return f.data, nil
		}
		if l.done != nil && !l.sentDone {
			l.sentDone = true
			return l.done, nil
		}
	}
	return nil, nil
}

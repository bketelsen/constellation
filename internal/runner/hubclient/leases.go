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
				keep := make([]frame, 0, len(l.events))
				bytes := 0
				for _, f := range l.events {
					if f.seq <= m.Seq {
						continue
					}
					keep = append(keep, f)
					bytes += len(f.data)
				}
				l.events, l.bytes = keep, bytes
			}
		case *runner.TaskAck:
			c.drop(m.LeaseID, nil)
		case *runner.LeaseLost:
			c.cfg.Logger.Warn("lease lost", "lease", m.LeaseID)
			c.drop(m.LeaseID, ErrLeaseLost)
		case *runner.TaskCancel:
			c.cancelled[string(m.LeaseID)] = struct{}{}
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

// drop forgets a lease. cause ends its task if that still runs. The caller
// holds c.mu.
func (c *Client) drop(id events.Ulid, cause error) {
	if l := c.find(id); l != nil {
		l.lost = true
		l.cancel(cause)
		c.leases = slices.DeleteFunc(c.leases, func(other *lease) bool { return other == l })
		c.pokeLeases()
	}
}

// wall returns t on the wall clock, without a monotonic reading. A monotonic
// clock stops while a machine sleeps, while the Hub's lease time keeps counting.
func wall(t time.Time) time.Time { return t.Round(0) }

// expireLeases forgets the leases that the Hub can no longer hold. This is the
// lease handback after a long offline period or a machine sleep: the runner
// stops the tasks instead of keeping slots and buffers for a lease that is gone.
func (c *Client) expireLeases(now time.Time) {
	now = wall(now)
	c.mu.Lock()
	defer c.mu.Unlock()
	var expired []*lease
	for _, l := range c.leases {
		if !l.deadline.IsZero() && !now.Before(l.deadline) {
			expired = append(expired, l)
		}
	}
	for _, l := range expired {
		c.cfg.Logger.Warn("lease expired without a Hub connection", "lease", l.LeaseID, "task", l.ID)
		c.drop(events.Ulid(l.LeaseID), ErrLeaseLost)
	}
}

// touchLeases gives every held lease a new local deadline after a heartbeat
// that the Hub answered. at is when the heartbeat was sent.
func (c *Client) touchLeases(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ttl <= 0 {
		return
	}
	until := wall(at).Add(c.ttl)
	for _, l := range c.leases {
		if until.After(wall(l.deadline)) {
			l.deadline = until
		}
	}
}

// watchLeases ends leases when their local deadline passes, also while Run
// waits to reconnect or a dial is stalled.
func (c *Client) watchLeases(ctx context.Context) {
	for {
		deadline := c.earliestDeadline()
		var due <-chan time.Time
		if !deadline.IsZero() {
			due = c.cfg.Clock.At(deadline)
		}
		select {
		case <-ctx.Done():
			return
		case <-c.leaseChanged:
			c.expireLeases(c.cfg.Clock.Now())
		case <-due:
			c.expireLeases(c.cfg.Clock.Now())
		}
	}
}

func (c *Client) pokeLeases() {
	select {
	case c.leaseChanged <- struct{}{}:
	default:
	}
}

func (c *Client) earliestDeadline() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	var earliest time.Time
	for _, l := range c.leases {
		if !l.deadline.IsZero() && (earliest.IsZero() || l.deadline.Before(earliest)) {
			earliest = l.deadline
		}
	}
	return earliest
}

// take starts an offered task. It rejects one that has to wait for a task here
// to stop: when the Hub ends a lease, that task may run on for a moment.
func (c *Client) take(ctx context.Context, offer *runner.LeaseOffer) {
	defer c.poke()
	id := string(offer.LeaseID)
	if _, ok := c.seen[id]; ok {
		return // repeated offer for a lease this connection already took
	}
	c.seen[id] = struct{}{}
	if _, ok := c.cancelled[id]; ok {
		c.rejects = append(c.rejects, runner.LeaseReject{LeaseID: offer.LeaseID, Reason: "cancelled before start"})
		return
	}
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
	var deadline time.Time
	if c.ttl > 0 {
		deadline = wall(c.cfg.Clock.Now()).Add(c.ttl)
	}
	l := &lease{seq: offer.LastSeq, deadline: deadline, Task: Task{
		ID: string(offer.TaskID), LeaseID: id, Attempt: offer.Attempt, Spec: offer.Spec}}
	taskCtx, cancel := context.WithCancelCause(ctx)
	l.cancel = cancel
	c.leases = append(c.leases, l)
	c.running[l.ID] = true
	c.pokeLeases()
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
		if ctx.Err() == nil && !l.lost {
			l.done = c.encodeDone(offer.LeaseID, result)
		}
	}()
}

// encodeDone falls back to a failed result that says why the real one cannot be
// sent, so that the task ends in any case.
func (c *Client) encodeDone(id events.Ulid, r Result) []byte {
	if r.Artifacts == nil {
		r.Artifacts = []string{}
	}
	raw, err := encode(c.cfg, runner.TaskDone{LeaseID: id, Status: r.Status, Summary: r.Summary, Artifacts: r.Artifacts})
	if err != nil {
		var badID invalidFrameID
		if errors.As(err, &badID) {
			_ = c.fail(fmt.Errorf("hubclient: cannot encode task result: %w", err))
			return nil
		}
		why := err.Error()
		raw, err = encode(c.cfg, runner.TaskDone{LeaseID: id, Status: runner.TaskDoneStatusFailed,
			Summary: "the result cannot be sent: " + why[:min(len(why), 1000)], Artifacts: []string{}})
		if err != nil {
			_ = c.fail(fmt.Errorf("hubclient: cannot encode task result: %w", err))
			return nil
		}
	}
	return raw
}

func (c *Client) emit(l *lease, b events.Body) error {
	if !runnerproto.RunnerMayWrite(b.Type) {
		return fmt.Errorf("a runner may not write %s", b.Type) // it would end the connection
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if l.lost || l.done != nil {
		return ErrLeaseLost
	}
	raw, err := c.encode(runner.TaskEvent{LeaseID: events.Ulid(l.LeaseID), Event: events.Event{
		ID: events.Ulid(ulid.Make().String()), Seq: l.seq + 1, Stream: "task/" + l.ID, TS: b.TS, Type: b.Type, Data: b.Data}})
	if err != nil {
		return err
	}
	limit := c.cfg.MaxBufferedBytes
	if limit <= 0 {
		limit = defaultMaxBufferedBytes
	}
	if l.bytes+len(raw) > limit {
		return fmt.Errorf("%w: %d bytes buffered, cap is %d", ErrBufferFull, l.bytes+len(raw), limit)
	}
	l.seq++
	l.events = append(l.events, frame{l.seq, raw})
	l.bytes += len(raw)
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
	beat := wall(c.cfg.Clock.Now()) // at once: a lease may be close to its end
	for {
		now := wall(c.cfg.Clock.Now())
		c.expireLeases(now)
		// Asked before each message: a long backlog must not delay a heartbeat.
		if !now.Before(beat) {
			raw, err := c.encode(c.heartbeat())
			if err != nil {
				return c.fail(err)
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
			c.touchLeases(now)
			beat = now.Add(every)
		}
		raw, err := c.next()
		if err != nil {
			return c.fail(err)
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
		return c.encode(reject)
	}
	for _, l := range c.leases {
		if !l.sentAccept {
			l.sentAccept = true
			return c.encode(runner.LeaseAccept{LeaseID: events.Ulid(l.LeaseID)})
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

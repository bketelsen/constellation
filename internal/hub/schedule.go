package hub

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/bketelsen/constellation/internal/hub/store"
)

// Run schedules tasks until ctx ends. Only one Hub may work on a database.
func (h *Hub) Run(ctx context.Context) error {
	defer h.hangUp()
	for {
		next, err := h.schedule(ctx)
		if err != nil && ctx.Err() == nil {
			h.Logger.Error("scheduler pass failed", "error", err)
			next = h.Clock.Now().Add(time.Second)
		}
		var timer <-chan time.Time
		if !next.IsZero() {
			timer = h.Clock.At(next)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-h.wake:
		case <-timer:
		}
	}
}

// schedule does one pass: it ends overdue leases, drops silent runners and
// offers every task that fits. It returns when the next pass is due without an
// event that asks for one earlier, zero for never.
func (h *Hub) schedule(ctx context.Context) (next time.Time, err error) {
	soonest := func(t time.Time) {
		if !t.IsZero() && (next.IsZero() || t.Before(next)) {
			next = t
		}
	}
	now := h.Clock.Now()
	if !h.nextPrune.IsZero() && !now.Before(h.nextPrune) {
		var before time.Time
		if h.retention > 0 {
			before = now.Add(-h.retention)
		}
		keep := 0
		if h.maxEvents > 0 {
			keep = h.maxEvents
		}
		deleted, err := h.Store.PruneEvents(ctx, before, keep)
		if err != nil {
			return next, err
		}
		if deleted > 0 {
			h.Logger.Info("events pruned", "count", deleted)
		}
		h.nextPrune = now.Add(h.pruneEvery())
	}
	soonest(h.nextPrune)
	expired, err := h.Store.Expire(ctx, h.MaxAttempts)
	if err != nil {
		return next, err
	}
	for _, id := range expired {
		h.Logger.Warn("lease lost", "task", id)
	}
	board, err := h.Store.Board(ctx)
	if err != nil {
		return next, err
	}
	soonest(board.NextExpiry)
	conns, silent := h.live()
	soonest(silent)
	h.mu.Lock()
	limits := h.limits
	h.mu.Unlock()

	for _, w := range board.Waiting {
		reason, until := limits.blocked(w, board.Usage)
		if reason == "" {
			var c *conn
			var t store.Task
			if t, err = h.Store.Task(ctx, w.ID); err != nil {
				if errors.Is(err, store.ErrUnreadable) {
					h.Logger.Error("queued task cannot be read", "task", w.ID, "error", err.Error()[:min(len(err.Error()), 8000)])
					if err := h.Store.FailTask(ctx, w.ID, "unreadable task: "+err.Error()); err != nil {
						return next, err
					}
					continue
				}
				return next, err
			}
			if c, reason, until = h.pick(t, conns, board.Usage); c != nil {
				ok, err := h.lease(ctx, w, c)
				if err != nil {
					return next, err
				}
				if ok {
					board.Usage.Take(w.Owner, w.Project, c.id)
					board.Usage.Starts[w.Provider] = append(board.Usage.Starts[w.Provider], h.Clock.Now())
					soonest(h.Clock.Now().Add(h.ttl))
				}
				continue
			}
		}
		soonest(until)
		if reason != w.Reason {
			if err := h.Store.SetReason(ctx, w.ID, reason); err != nil {
				return next, err
			}
		}
	}
	return next, nil
}

// pick returns the fitting runner with the most free slots, or why there is
// none. A runner that just rejected the task is asked again only later; until
// says when.
func (h *Hub) pick(t store.Task, conns []*conn, u store.Usage) (best *conn, reason string, until time.Time) {
	reason = noRunner
	fits, free := false, 0
	for _, c := range conns {
		if c.ctx.Err() != nil {
			continue // it is about to leave
		}
		why := h.Match(t.Spec, c.Runner)
		if why == "" {
			if at := c.rejected(t.ID); h.Clock.Now().Before(at) {
				if why = t.Reason; until.IsZero() || at.Before(until) {
					until = at
				}
			}
		}
		if why != "" {
			if reason == noRunner {
				reason = why
			}
			continue
		}
		fits = true
		if n := c.slots - u.Runners[c.id]; n > free {
			best, free = c, n
		}
	}
	if fits && best == nil {
		reason = runnerFull
	}
	return best, reason, until
}

// lease gives a task to a runner and sends the offer. It reports false when the
// task was cancelled or the runner left meanwhile.
func (h *Hub) lease(ctx context.Context, w store.Waiting, c *conn) (bool, error) {
	h.offerMu.Lock()
	defer h.offerMu.Unlock()
	offer, err := h.Store.Lease(ctx, w.ID, c.id, h.Clock.Now().Add(h.ttl))
	if errors.Is(err, store.ErrNotQueued) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	offer.LeaseTtlMs = int(h.ttl.Milliseconds())
	if !c.offer(offer) {
		_, err := h.Store.Reject(ctx, c.id, string(offer.LeaseID), "connection lost")
		return false, err
	}
	h.Logger.Info("task leased", "task", w.ID, "lease", offer.LeaseID, "runner", c.Name, "attempt", offer.Attempt)
	return true, nil
}

// live returns the runners that were heard from within the lease time, by name,
// and drops the others. silent is when the next one is due.
func (h *Hub) live() (conns []*conn, silent time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.Clock.Now()
	for _, c := range h.conns {
		due := c.lastSeen().Add(h.ttl)
		if !due.After(now) {
			c.end(errors.New("no message within the lease time"))
			delete(h.conns, c.id)
			continue
		}
		conns = append(conns, c)
		if silent.IsZero() || due.Before(silent) {
			silent = due
		}
	}
	slices.SortFunc(conns, func(a, b *conn) int { return cmp.Compare(a.Name, b.Name) })
	return conns, silent
}

// hangUp ends every connection and lets no new one in.
func (h *Hub) hangUp() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, c := range h.conns {
		c.end(errors.New("the Hub is stopping"))
	}
	h.conns = nil
}

// pruneEvery is how often the scheduler applies the retention policy: at most
// hourly, and more often when the retention age is shorter than an hour.
func (h *Hub) pruneEvery() time.Duration {
	if h.retention > 0 && h.retention < time.Hour {
		return h.retention
	}
	return time.Hour
}

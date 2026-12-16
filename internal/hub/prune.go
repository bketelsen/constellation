package hub

import (
	"context"

	"github.com/bketelsen/constellation/internal/hub/store"
)

const (
	// pruneBatch is the most events that one transaction removes. Runners wait for it.
	pruneBatch = 500
	// MinKeepDays are the fewest days that transcripts can be kept. A wrong number must not
	// remove the work of this week.
	MinKeepDays = 7
)

// Prune removes the transcripts of work that ended more than so many days ago, once a day
// until ctx ends (ADR-0026). What it removes is gone for good.
//
// It counts days and does not compare times. A day begins 24 hours after the last one, by the timer of
// this process. Only a Hub that starts has to take the time of the last day from the database, so a
// clock that is wrong then makes at most one day too early.
func (h *Hub) Prune(ctx context.Context, days int) {
	days = max(days, MinKeepDays)
	due, err := h.Store.NextDay(ctx)
	for {
		now := h.Clock.Now()
		if latest := now.Add(store.Day); err != nil || due.After(latest) {
			due = latest // the last day is from the future, or not known
		}
		if err != nil && ctx.Err() == nil {
			h.Logger.Error("old transcripts were not all removed", "error", err, "next", due.UTC())
		}
		if due.After(now) {
			select {
			case <-ctx.Done():
				return
			case <-h.Clock.At(due):
			}
		}
		if ctx.Err() != nil {
			return
		}
		due = h.Clock.Now().Add(store.Day)
		err = h.prune(ctx, days)
	}
}

// prune begins a day and removes what is old then. When it ends early, the next day has the rest.
func (h *Hub) prune(ctx context.Context, days int) error {
	if err := h.Store.BeginDay(ctx); err != nil {
		return err
	}
	old, err := h.Store.OldTranscripts(ctx, days)
	if err != nil {
		return err
	}
	var events int64
	for _, id := range old {
		for n := int64(pruneBatch); n == pruneBatch; events += n {
			if n, err = h.Store.RemoveTranscript(ctx, id, pruneBatch); err != nil {
				return err
			}
		}
	}
	if len(old) > 0 {
		h.Logger.Info("old transcripts removed", "tasks", len(old), "events", events)
	}
	return nil
}

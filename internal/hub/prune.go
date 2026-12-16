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
// It counts days and does not compare times. A day begins 24 hours after the last one by the steady clock
// of this process, which no change of the time of day moves. Only a Hub that starts has to take the time of the last
// day from the database, so a wrong time then makes at most one day too early.
//
// With 0 days it removes nothing and forgets the days that were counted, so that nothing goes at once when
// the owner turns it on again.
func (h *Hub) Prune(ctx context.Context, days int) {
	if days == 0 {
		if err := h.Store.ForgetDays(ctx); err != nil && ctx.Err() == nil {
			h.Logger.Error("the days for the removal of transcripts are still counted", "error", err)
		}
		return
	}
	days = max(days, MinKeepDays)
	now, wait := h.Clock.Now(), store.Day
	due, err := h.Store.NextDay(ctx)
	if err != nil {
		h.Logger.Error("old transcripts are not removed today", "error", err)
	} else {
		wait = min(wait, due.Sub(now)) // the last day can be from the future
	}
	for {
		// The clock can wake this early, when the time of day was changed. Times that come from
		// Now know the steady clock too, so the loop waits for the rest.
		for due := now.Add(wait); due.After(now); now = h.Clock.Now() {
			select {
			case <-ctx.Done():
				return
			case <-h.Clock.At(now.Add(due.Sub(now))):
			}
		}
		if err := h.prune(ctx, days); err != nil && ctx.Err() == nil {
			h.Logger.Error("old transcripts are not all removed today", "error", err)
		}
		if ctx.Err() != nil {
			return
		}
		now, wait = h.Clock.Now(), store.Day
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

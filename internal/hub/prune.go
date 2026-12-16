package hub

import (
	"context"
	"time"
)

const (
	// pruneEvery is the time between two looks for old transcripts.
	pruneEvery = 24 * time.Hour
	// pruneBatch is the most events that one transaction removes. Runners wait for it.
	pruneBatch = 500
	// MinKeep is the shortest time that transcripts can be kept. A wrong number must not
	// remove the work of this week.
	MinKeep = 7 * 24 * time.Hour
)

// Prune removes the transcripts of work that ended longer ago than keep, now and then once a day,
// until ctx ends (ADR-0026). What it removes is gone for good.
func (h *Hub) Prune(ctx context.Context, keep time.Duration) {
	keep = max(keep, MinKeep)
	for {
		tasks, events, err := h.prune(ctx, h.Clock.Now().Add(-keep))
		if events > 0 {
			h.Logger.Info("old transcripts removed", "tasks", tasks, "events", events)
		}
		if err != nil && ctx.Err() == nil {
			h.Logger.Error("old transcripts were not all removed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-h.Clock.At(h.Clock.Now().Add(pruneEvery)):
		}
	}
}

// prune does one pass. One that ends early leaves the rest to the next one.
func (h *Hub) prune(ctx context.Context, before time.Time) (tasks, events int64, err error) {
	old, err := h.Store.OldTranscripts(ctx, before)
	if err != nil {
		return 0, 0, err
	}
	for _, id := range old {
		for n := int64(pruneBatch); n == pruneBatch; events += n {
			if n, err = h.Store.RemoveTranscript(ctx, id, pruneBatch); err != nil {
				return tasks, events, err
			}
		}
		tasks++
	}
	return tasks, events, nil
}

package store_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/project"
)

func openAt(t *testing.T, path string, c *clock.Fake) *store.Store {
	t.Helper()
	s, err := store.Open(ctx, path, c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

// The spec cache must not hide a stored row that an operator or a bad upgrade
// made unreadable, and it must pick up a changed row.
func TestSpecCacheChecksTheStoredJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.db")
	s := open(t, path)
	task, err := s.CreateTask(ctx, taskSpec, store.UserStarted)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Task(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close() //nolint:errcheck // the test is over
	if _, err := raw.ExecContext(ctx, "UPDATE tasks SET spec = ? WHERE id = ?", `{"agentId":""}`, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Task(ctx, task.ID); !errors.Is(err, store.ErrUnreadable) {
		t.Errorf("after corrupting the row: %v, want %v", err, store.ErrUnreadable)
	}
	changed := taskSpec
	changed.AgentID = "reviewer"
	next, err := json.Marshal(changed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, "UPDATE tasks SET spec = ? WHERE id = ?", string(next), task.ID); err != nil {
		t.Fatal(err)
	}
	got, err := s.Task(ctx, task.ID)
	if err != nil || got.Spec.AgentID != "reviewer" {
		t.Errorf("after changing the row: %+v, %v; want agent reviewer", got, err)
	}
}

// Concurrent event writes share the store's batch transaction. A bad event
// returns ErrBadEvent without losing the good events written beside it.
func TestConcurrentTaskEventWrites(t *testing.T) {
	c := clock.NewFake(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	s := openAt(t, filepath.Join(t.TempDir(), "hub.db"), c)
	runner := "01JF8Z5Y0Q4M3V7K2N6P9R1T3W"
	if err := s.AddToken(ctx, store.Token{ID: runner, Kind: "runner", Name: "r", Hash: []byte("h")},
		&store.Trust{Isolation: project.RunnerIsolationSandbox}); err != nil {
		t.Fatal(err)
	}
	const good = 8
	type held struct{ task, lease string }
	leases := make([]held, 0, good+1)
	for range good + 1 {
		task, err := s.CreateTask(ctx, taskSpec, store.UserStarted)
		if err != nil {
			t.Fatal(err)
		}
		offer, err := s.Lease(ctx, task.ID, runner, c.Now().Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		leases = append(leases, held{task.ID, string(offer.LeaseID)})
	}
	errc := make(chan error, good+1)
	for i, h := range leases {
		go func() {
			ev := delta("task/"+h.task, 1)
			if i == good {
				ev.Seq = 2
				if err := s.AppendTaskEvent(ctx, runner, h.lease, &ev); !errors.Is(err, store.ErrBadEvent) {
					errc <- err
					return
				}
				errc <- nil
				return
			}
			errc <- s.AppendTaskEvent(ctx, runner, h.lease, &ev)
		}()
	}
	for range leases {
		if err := <-errc; err != nil && !errors.Is(err, store.ErrBadEvent) {
			t.Fatalf("event write: %v", err)
		}
	}
	for i, h := range leases {
		entries, err := s.EventsAfter(ctx, 0, []string{"task/" + h.task}, 10)
		if err != nil {
			t.Fatal(err)
		}
		if i == good {
			if len(entries) != 0 {
				t.Errorf("bad event was stored: %v", entries)
			}
		} else if len(entries) != 1 {
			t.Errorf("good event %d: %v; want 1 event", i, entries)
		}
	}
}

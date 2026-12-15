package extension

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/events"
)

type recorder struct {
	name string
	got  chan int
	fail int // the seq that it does not take
}

func (r *recorder) Name() string               { return r.name }
func (r *recorder) Events() []events.EventType { return []events.EventType{events.EventTypeTaskState} }
func (r *recorder) Deliver(ctx context.Context, ev events.Event) error {
	if ev.Seq == r.fail {
		return errors.New("not now")
	}
	select {
	case r.got <- ev.Seq:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func open(t *testing.T) (*store.Store, func(n int)) {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "hub.db"), clock.NewFake(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return db, func(n int) {
		t.Helper()
		for range n {
			_, err := db.Append(context.Background(), "task-state/x", events.EventTypeTaskState, events.TaskStateChange{State: events.TaskStateQueued})
			if err == nil {
				_, err = db.Append(context.Background(), "plugin/x", events.EventTypePluginState, events.PluginState{PluginID: "x", Version: "1", State: events.PluginStateStateReady})
			}
			if err != nil {
				t.Fatal(err)
			}
		}
	}
}

func (r *recorder) want(t *testing.T, from, to int) {
	t.Helper()
	for want := from; want <= to; want++ {
		if got := <-r.got; got != want {
			t.Fatalf("%s got event %d, want %d", r.name, got, want)
		}
	}
}

// A subscriber gets the events of its types since the Hub started, in order and
// once, and goes on where it was when it registers again.
func TestSubscribe(t *testing.T) {
	db, add := open(t)
	add(3)
	r, err := New(t.Context(), db, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	add(2 * batch)
	slow := &recorder{name: "slow", got: make(chan int)}
	removeSlow, err := r.Subscribe(slow)
	if err != nil {
		t.Fatal(err)
	}
	a := &recorder{name: "a", got: make(chan int)}
	remove, err := r.Subscribe(a)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Subscribe(a); err == nil {
		t.Error("the same name registered twice")
	}
	a.want(t, 4, 3+2*batch) // although the slow one has not taken its first
	add(1)
	a.want(t, 4+2*batch, 4+2*batch)
	remove()
	remove() // does nothing
	add(2)
	again := &recorder{name: "a", got: make(chan int)}
	if remove, err = r.Subscribe(again); err != nil {
		t.Fatal(err)
	}
	again.want(t, 5+2*batch, 6+2*batch)
	remove()
	slow.want(t, 4, 5)
	removeSlow()
}

// An event that did not arrive comes again after the next registration.
func TestSubscriptionEnds(t *testing.T) {
	db, add := open(t)
	r, err := New(t.Context(), db, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	a := &recorder{name: "a", got: make(chan int), fail: 2}
	remove, err := r.Subscribe(a)
	if err != nil {
		t.Fatal(err)
	}
	add(3)
	a.want(t, 1, 1)
	r.mu.Lock()
	ended := r.feeds["a"].done
	r.mu.Unlock()
	<-ended
	remove()
	a.fail = 0
	if remove, err = r.Subscribe(a); err != nil {
		t.Fatal(err)
	}
	a.want(t, 2, 3)
	remove()
}

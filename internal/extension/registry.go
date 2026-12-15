// Package extension is the Hub's extension registry: the Go interfaces of the
// extension points, and who is registered at each. What is built into the Hub
// and what a plugin adds (internal/pluginhost) register in the same way.
package extension

import (
	"context"
	"fmt"
	"log/slog"
	"sync"

	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/events"
)

// Subscriber reacts to events of the log.
type Subscriber interface {
	// Name is unique among the registered subscribers.
	Name() string
	// Events are the types it wants.
	Events() []events.EventType
	// Deliver hands over one event, one at a time and in log order. It may take
	// its time: only this subscriber waits. It returns when ctx ends. An error
	// says that the event did not arrive, and ends the subscription.
	Deliver(ctx context.Context, ev events.Event) error
}

// batch is how many events the registry holds for one subscriber. The others
// wait in the log.
const batch = 16

// Registry knows the extensions of one Hub. Its methods are safe for concurrent
// use.
type Registry struct {
	db     *store.Store
	logger *slog.Logger
	start  int64 // the end of the log when the Hub started

	mu     sync.Mutex
	feeds  map[string]*feed
	passed map[string]int64 // position in the log, by subscriber
}

type feed struct {
	stop context.CancelFunc
	done chan struct{}
}

// New returns an empty registry. Its subscribers get the events from now on.
func New(ctx context.Context, db *store.Store, logger *slog.Logger) (*Registry, error) {
	end, err := db.End(ctx)
	return &Registry{db: db, logger: logger, start: end, feeds: map[string]*feed{}, passed: map[string]int64{}}, err
}

// Subscribe registers a subscriber until remove is called, which returns when no
// Deliver is running any more. A name that registers again goes on after the
// last event that it got.
func (r *Registry) Subscribe(s Subscriber) (remove func(), err error) {
	name := s.Name()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.feeds[name] != nil {
		return nil, fmt.Errorf("a subscriber %q is registered already", name)
	}
	if _, known := r.passed[name]; !known {
		r.passed[name] = r.start
	}
	ctx, stop := context.WithCancel(context.Background())
	f := &feed{stop, make(chan struct{})}
	r.feeds[name] = f
	go func() {
		defer close(f.done)
		if err := r.feed(ctx, s, name); err != nil && ctx.Err() == nil {
			r.logger.Warn("subscription ended", "subscriber", name, "error", err)
		}
	}()
	return sync.OnceFunc(func() {
		f.stop()
		<-f.done
		r.mu.Lock()
		defer r.mu.Unlock()
		delete(r.feeds, name)
	}), nil
}

// feed delivers events until ctx ends or one does not arrive.
func (r *Registry) feed(ctx context.Context, s Subscriber, name string) error {
	types := s.Events()
	for {
		changed := r.db.Changed()
		r.mu.Lock()
		pos := r.passed[name]
		r.mu.Unlock()
		entries, next, err := r.db.EventsOfTypes(ctx, pos, types, batch)
		if err != nil {
			return fmt.Errorf("read the log: %w", err)
		}
		for _, e := range entries {
			if err := s.Deliver(ctx, e.Event); err != nil {
				return err
			}
			r.pass(name, e.Pos)
		}
		r.pass(name, next)
		if len(entries) == batch {
			continue
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (r *Registry) pass(name string, pos int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.passed[name] = pos
}

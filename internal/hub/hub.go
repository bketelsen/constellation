// Package hub is the core of the Hub: it leases queued tasks to connected
// runners within the slot limits, takes their events and results, and streams
// the event log to clients. internal/hub/store keeps all state, so a restarted
// Hub goes on where it stopped.
package hub

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/internal/runnerproto"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

// Runner is a connected runner, as Match sees it: Trust is from the Hub's
// registration, Hello is what the runner says about itself.
type Runner struct {
	Name  string
	Trust store.Trust
	Hello runner.Hello
}

// Config configures a Hub.
type Config struct {
	Store  *store.Store
	Clock  clock.Clock
	Logger *slog.Logger
	Limits Limits
	// Match says why a task must not run on a runner, or "" when it may. It
	// decides on trust, so there is no default.
	Match func(runner.TaskSpec, Runner) string
	// Heartbeat is the time between a runner's heartbeats, 5 s by default. A
	// lease ends after three times that without one.
	Heartbeat time.Duration
	// MaxAttempts is the number of leases that a task may lose, 3 by default.
	MaxAttempts int
	// EventRetention is how long the Hub keeps events. 0 uses
	// DefaultEventRetention; a negative value keeps events forever.
	EventRetention time.Duration
	// MaxEvents is the most events the Hub keeps. 0 uses DefaultMaxEvents; a
	// negative value keeps any number.
	MaxEvents int
}

// Retention defaults. A negative EventRetention or MaxEvents turns that limit
// off.
const (
	DefaultEventRetention = 7 * 24 * time.Hour
	DefaultMaxEvents      = 1_000_000
)

// Hub runs tasks on runners. Create it with New, serve Handler and call Run.
type Hub struct {
	Config
	ttl       time.Duration
	wake      chan struct{}
	retention time.Duration
	maxEvents int
	nextPrune time.Time

	// offerMu orders task.cancel and lease.offer messages, so a cancellation
	// cannot pass a resend between its store snapshot and its send.
	offerMu sync.Mutex

	mu     sync.Mutex
	limits Limits
	conns  map[string]*conn // by runner id, nil once Run has ended
}

// maxHeartbeat keeps the lease time within the schema's hour.
const maxHeartbeat = 20 * time.Minute

// New checks the configuration and returns a Hub. It gives every lease one new
// lease time, because no heartbeat could reach the Hub while it was down. It
// does so before there is a Handler, so no runner that comes back is told that
// its lease is lost.
func New(ctx context.Context, cfg Config) (*Hub, error) {
	if cfg.Store == nil || cfg.Clock == nil || cfg.Logger == nil || cfg.Match == nil {
		return nil, errors.New("hub: Store, Clock, Logger and Match are required")
	}
	if cfg.Heartbeat == 0 {
		cfg.Heartbeat = 5 * time.Second
	}
	if cfg.Heartbeat < time.Millisecond || cfg.Heartbeat > maxHeartbeat {
		return nil, fmt.Errorf("hub: Heartbeat %s is not between 1ms and %s", cfg.Heartbeat, maxHeartbeat)
	}
	if cfg.MaxAttempts == 0 {
		cfg.MaxAttempts = 3
	}
	if cfg.EventRetention == 0 {
		cfg.EventRetention = DefaultEventRetention
	}
	if cfg.MaxEvents == 0 {
		cfg.MaxEvents = DefaultMaxEvents
	}
	if err := cfg.Store.Lock(); err != nil {
		return nil, err
	}
	ttl := 3 * cfg.Heartbeat
	if err := cfg.Store.ExtendLeases(ctx, cfg.Clock.Now().Add(ttl)); err != nil {
		return nil, errors.Join(err, cfg.Store.Unlock())
	}
	h := &Hub{Config: cfg, ttl: ttl, wake: make(chan struct{}, 1), limits: cfg.Limits, conns: map[string]*conn{},
		retention: cfg.EventRetention, maxEvents: cfg.MaxEvents}
	if h.retention > 0 || h.maxEvents > 0 {
		h.nextPrune = cfg.Clock.Now()
	}
	return h, nil
}

// Handler serves the runner connection and the event stream.
func (h *Hub) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+runnerproto.Path, h.guard(auth.Runner, h.serveRunner))
	mux.HandleFunc("GET /v1/events", h.guard(auth.Client, h.serveEvents))
	mux.HandleFunc("GET /v1/snapshot", h.guard(auth.Client, h.serveSnapshot))
	return mux
}

// CreateTask queues a task.
func (h *Hub) CreateTask(ctx context.Context, spec runner.TaskSpec, p store.Priority) (store.Task, error) {
	t, err := h.Store.CreateTask(ctx, spec, p)
	h.poke()
	return t, err
}

// CancelTask ends a queued task, or tells the runner that holds it to stop. The
// task then ends when the runner confirms or its lease runs out.
func (h *Hub) CancelTask(ctx context.Context, id string) error {
	h.offerMu.Lock()
	defer h.offerMu.Unlock()
	runnerID, leaseID, err := h.Store.Cancel(ctx, id)
	if err != nil {
		return err
	}
	if c := h.conn(runnerID); c != nil {
		c.offer(runner.TaskCancel{LeaseID: events.Ulid(leaseID)}) // if this fails, the next heartbeat says it again
	}
	h.poke()
	return nil
}

// SetLimits changes the slot limits. Running tasks keep their slots.
func (h *Hub) SetLimits(l Limits) {
	h.mu.Lock()
	h.limits = l
	h.mu.Unlock()
	h.poke()
}

// poke asks for a scheduler pass.
func (h *Hub) poke() {
	select {
	case h.wake <- struct{}{}:
	default: // one is due already
	}
}

func (h *Hub) conn(runnerID string) *conn {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.conns[runnerID]
}

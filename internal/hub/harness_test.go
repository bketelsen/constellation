package hub_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/oklog/ulid/v2"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/internal/runnerproto"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
)

const (
	beat = 5 * time.Second
	ttl  = 3 * beat
	// patience ends a test that hangs. No test waits for it to pass.
	patience = 30 * time.Second
)

// fixture is a Hub on a real database and a real HTTP server, with a clock that
// only the test moves.
type fixture struct {
	t     *testing.T
	path  string
	clock *clock.Fake
	log   *syncBuffer

	cfg  hub.Config
	db   *store.Store
	hub  *hub.Hub
	url  string
	stop func()
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func start(t *testing.T, limits hub.Limits, options ...func(*hub.Config)) *fixture {
	t.Helper()
	f := &fixture{t: t, path: filepath.Join(t.TempDir(), "hub.db"), log: &syncBuffer{},
		clock: clock.NewFake(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))}
	f.cfg = hub.Config{Clock: f.clock, Limits: limits, Heartbeat: beat, MaxAttempts: 3,
		Logger: slog.New(slog.NewTextHandler(f.log, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Match:  func(runner.TaskSpec, hub.Runner) hub.Refusal { return hub.Refusal{} }}
	for _, o := range options {
		o(&f.cfg)
	}
	f.boot()
	t.Cleanup(func() { f.stop() })
	return f
}

// boot starts the Hub on the database, also after stop.
func (f *fixture) boot() { f.open()() }

// open serves the Hub, which makes no scheduler pass before run is called.
func (f *fixture) open() (run func()) {
	f.t.Helper()
	db, err := store.Open(context.Background(), f.path, f.clock)
	f.ok(err)
	f.db, f.cfg.Store = db, db
	f.hub, err = hub.New(context.Background(), f.cfg)
	f.ok(err)
	srv := httptest.NewServer(f.hub.Handler())
	f.url = srv.URL
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	run = sync.OnceFunc(func() { go func() { ended <- f.hub.Run(ctx) }() })
	f.stop = sync.OnceFunc(func() {
		cancel()
		run()
		if err := <-ended; err != nil {
			f.t.Errorf("Run: %v", err)
		}
		srv.CloseClientConnections()
		srv.Close()
		f.ok(db.Close())
	})
	return run
}

func (f *fixture) ok(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}

// until waits for a condition that changes with the event log.
func (f *fixture) until(what string, cond func() bool) {
	f.t.Helper()
	deadline := time.After(patience)
	for {
		changed := f.db.Changed()
		if cond() {
			return
		}
		select {
		case <-changed:
		case <-deadline:
			f.t.Fatalf("still not: %s", what)
		}
	}
}

func (f *fixture) task(id string) store.Task {
	f.t.Helper()
	task, err := f.db.Task(context.Background(), id)
	f.ok(err)
	return task
}

func (f *fixture) untilState(id string, want events.TaskState, reason string) {
	f.t.Helper()
	f.until(fmt.Sprintf("%s (%s), have %s (%s)", want, reason, f.task(id).State, f.task(id).Reason), func() bool {
		task := f.task(id)
		return task.State == want && task.Reason == reason
	})
}

// spec is a task of a project. The options set owner/project and provider.
func spec(owner, name string, options ...func(*runner.TaskSpec)) runner.TaskSpec {
	s := runner.TaskSpec{AgentID: "coder", Prompt: "Fix it.", ProjectVersion: 1,
		Model:   sidecar.Model{Kind: sidecar.ModelKindScripted, Script: []sidecar.ModelScriptElem{{}}},
		Project: project.ProjectSpec{Project: project.Name(name), Owner: project.Name(owner), Repo: "https://example.com/r.git"}}
	for _, o := range options {
		o(&s)
	}
	return s
}

// create saves the spec's project, if the registry does not have it, and queues
// a task.
func (f *fixture) create(s runner.TaskSpec) string {
	f.t.Helper()
	return f.queue(s, store.UserStarted)
}

func (f *fixture) queue(s runner.TaskSpec, p store.Priority) string {
	f.t.Helper()
	f.apply(s.Project)
	task, err := f.hub.CreateTask(context.Background(), newTask(s), p)
	f.ok(err)
	return task.ID
}

// apply saves a spec, and approves it when it weakens the project.
func (f *fixture) apply(p project.ProjectSpec) api.ProjectVersion {
	f.t.Helper()
	v, _, err := f.hub.ApplyProject(context.Background(), p, "laptop", "")
	if waits, ok := errors.AsType[*store.WaitsError](err); ok {
		f.ok(f.db.DecideProposal(context.Background(), string(waits.Proposal.ID), true, store.Machine, ""))
		f.hub.Wake()
		v, err = f.db.Project(context.Background(), string(p.Project), 0)
	}
	f.ok(err)
	return v
}

func newTask(s runner.TaskSpec) api.NewTask {
	return api.NewTask{Project: s.Project.Project, AgentID: s.AgentID, Model: s.Model, Prompt: s.Prompt}
}

// machine is a registered runner. The test plays its part by hand.
type machine struct {
	f         *fixture
	id, token string
	slots     int
	labels    []project.Label
	facts     runner.Facts
	ws        *websocket.Conn
	early     []*runner.LeaseOffer // read by end, before the ack that it waited for
	offered   map[events.Ulid]bool // the leases that this connection was offered
}

func (f *fixture) register(name string, slots int, trust store.Trust) *machine {
	f.t.Helper()
	if trust.Isolation == "" {
		trust.Isolation = project.RunnerIsolationSandbox
	}
	id, token, err := auth.NewRunner(context.Background(), f.db, name, trust)
	f.ok(err)
	return &machine{f: f, id: id, token: token, slots: slots, labels: []project.Label{"gpu"},
		facts: runner.Facts{Os: "linux", Arch: "amd64", Cpus: 1, MemoryMiB: 1, Tools: runner.FactsTools{}}}
}

// connected registers a runner and connects it.
func (f *fixture) connected(name string, slots int) *machine {
	f.t.Helper()
	m := f.register(name, slots, store.Trust{})
	m.connect()
	return m
}

func (m *machine) hello() runner.Hello {
	return runner.Hello{RunnerID: events.Ulid(m.id), Version: "test", Slots: m.slots, Labels: m.labels, Facts: m.facts}
}

func (f *fixture) dial(token string, protocols ...string) (*websocket.Conn, *http.Response, error) {
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	header := http.Header{}
	if token != "" {
		header.Set("Authorization", "Bearer "+token)
	}
	if len(protocols) == 0 {
		protocols = runnerproto.Subprotocols
	}
	return websocket.Dial(ctx, f.url+runnerproto.Path, &websocket.DialOptions{Subprotocols: protocols, HTTPHeader: header})
}

func (m *machine) connect() runner.Config {
	m.f.t.Helper()
	return m.connectWith(runnerproto.Subprotocols...)
}

func (m *machine) connectWith(protocols ...string) runner.Config {
	m.f.t.Helper()
	ws, _, err := m.f.dial(m.token, protocols...)
	m.f.ok(err)
	m.f.t.Cleanup(func() { _ = ws.CloseNow() })
	m.ws, m.offered = ws, map[events.Ulid]bool{}
	m.send(m.hello())
	return expect[runner.Welcome](m).Config
}

func (m *machine) send(data any) {
	m.f.t.Helper()
	raw, err := runnerproto.Encode(data)
	m.f.ok(err)
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	m.f.ok(m.ws.Write(ctx, websocket.MessageText, raw))
}

func (m *machine) read() (any, error) {
	if len(m.early) > 0 {
		offer := m.early[0]
		m.early = m.early[1:]
		return offer, nil
	}
	return m.receive()
}

// receive skips a repeated offer, as the real runner does: the Hub sends one twice
// when it leases a task while the runner connects.
func (m *machine) receive() (any, error) {
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	for {
		_, raw, err := m.ws.Read(ctx)
		if err != nil {
			return nil, err
		}
		data, err := runnerproto.Decode(raw)
		if offer, ok := data.(*runner.LeaseOffer); ok {
			if m.offered[offer.LeaseID] {
				continue
			}
			m.offered[offer.LeaseID] = true
		}
		return data, err
	}
}

// expect reads the next message, which must be a T.
func expect[T any](m *machine) T {
	m.f.t.Helper()
	data, err := m.read()
	if err != nil {
		m.f.t.Fatalf("want %T: %v", *new(T), err)
	}
	got, ok := data.(*T)
	if !ok {
		m.f.t.Fatalf("got %T, want %T", data, *new(T))
	}
	return *got
}

// expectClosed wants the Hub to end the connection, with a text if it is not "".
func (m *machine) expectClosed(text string) {
	m.f.t.Helper()
	data, err := m.read()
	if err == nil {
		m.f.t.Fatalf("got %T, want the end of the connection", data)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		m.f.t.Fatalf("the Hub does not end the connection within %v", patience)
	}
	if text != "" && (websocket.CloseStatus(err) != websocket.StatusPolicyViolation || !strings.Contains(err.Error(), text)) {
		m.f.t.Errorf("connection ended with %v, want a policy violation with %q", err, text)
	}
}

// quiet shows that the Hub has sent nothing: the answer to a call about a lease
// that never was is the next message.
func (m *machine) quiet() {
	m.f.t.Helper()
	id := newID()
	m.send(runner.ToolCall{LeaseID: id, CallID: "c", Name: "n", Args: runner.ToolCallArgs{}})
	if got := expect[runner.LeaseLost](m); got.LeaseID != id {
		m.f.t.Fatalf("lost %s, want %s", got.LeaseID, id)
	}
}

// accept takes the next offer, which must be for the task.
func (m *machine) accept(taskID string) runner.LeaseOffer {
	m.f.t.Helper()
	offer := expect[runner.LeaseOffer](m)
	if string(offer.TaskID) != taskID {
		m.f.t.Fatalf("offered %s, want %s", offer.TaskID, taskID)
	}
	m.send(runner.LeaseAccept{LeaseID: offer.LeaseID})
	m.f.untilState(taskID, events.TaskStateRunning, "")
	return offer
}

func (m *machine) finish(lease events.Ulid, summary string) {
	m.f.t.Helper()
	m.end(lease, runner.TaskDoneStatusDone, summary)
}

// end ends a task and waits for the ack. The slot is free before the Hub sends
// the ack, so offers can come first: they stay the next messages to read.
func (m *machine) end(lease events.Ulid, status runner.TaskDoneStatus, summary string) {
	m.f.t.Helper()
	m.send(runner.TaskDone{LeaseID: lease, Status: status, Summary: summary, Artifacts: []string{}})
	for {
		data, err := m.receive()
		if err != nil {
			m.f.t.Fatalf("want the ack for %s: %v", lease, err)
		}
		switch got := data.(type) {
		case *runner.LeaseOffer:
			m.early = append(m.early, got)
			continue
		case *runner.TaskAck:
			if got.LeaseID != lease {
				m.f.t.Fatalf("ack for %s, want %s", got.LeaseID, lease)
			}
		default:
			m.f.t.Fatalf("got %T, want the ack for %s", data, lease)
		}
		return
	}
}

// pass moves the clock one heartbeat at a time, with a heartbeat of each
// runner for its leases.
func (f *fixture) pass(d time.Duration, beats map[*machine][]events.Ulid) {
	f.t.Helper()
	for ; d > 0; d -= beat {
		f.clock.Advance(min(d, beat))
		for m, leases := range beats {
			m.send(runner.Heartbeat{Leases: append([]events.Ulid{}, leases...)})
			m.quiet() // the Hub has handled it
		}
	}
}

func newID() events.Ulid { return events.Ulid(ulid.Make().String()) }

// delta is the event with a seq of a task's stream.
func delta(taskID string, seq int, text string) events.Event {
	raw, err := json.Marshal(events.Delta{MessageID: "m", Delta: text})
	if err != nil {
		panic(err)
	}
	return events.Event{ID: newID(), Seq: seq, Stream: "task/" + taskID, TS: time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC), Type: events.EventTypeTextDelta, Data: raw}
}

// states returns the task.state events of a task as "state (reason)".
func (f *fixture) states(taskID string) (out []string) {
	f.t.Helper()
	entries, err := f.db.EventsAfter(context.Background(), 0, store.TaskStreams(taskID), 10000)
	f.ok(err)
	for _, e := range entries {
		if e.Event.Type != events.EventTypeTaskState {
			continue
		}
		var s events.TaskStateChange
		f.ok(json.Unmarshal(e.Event.Data, &s))
		text := string(s.State)
		if s.Reason != nil {
			text += " (" + *s.Reason + ")"
		}
		out = append(out, text)
	}
	return out
}

func (f *fixture) wantStates(taskID string, want ...string) {
	f.t.Helper()
	if got := f.states(taskID); !slices.Equal(got, want) {
		f.t.Errorf("states\n got %q\nwant %q", got, want)
	}
}

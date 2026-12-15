package hubclient_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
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
	"github.com/bketelsen/constellation/internal/runner/hubclient"
	"github.com/bketelsen/constellation/internal/runnerproto"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
)

// patience ends a test that hangs. No test waits for it to pass.
const patience = 30 * time.Second

var epoch = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

// call is one Execute, which the test plays by hand.
type call struct {
	ctx  context.Context
	task hubclient.Task
	emit func(events.Body) error
	end  func(hubclient.Result, error)
}

type executor chan call

func (e executor) Execute(ctx context.Context, task hubclient.Task, emit func(events.Body) error) (hubclient.Result, error) {
	type outcome struct {
		result hubclient.Result
		err    error
	}
	ended := make(chan outcome, 1)
	e <- call{ctx, task, emit, func(r hubclient.Result, err error) { ended <- outcome{r, err} }}
	o := <-ended
	return o.result, o.err
}

func get[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(patience):
		t.Fatalf("no %s", what)
		panic("unreachable")
	}
}

func newID() events.Ulid { return events.Ulid(ulid.Make().String()) }

func hello(id string, slots int) runner.Hello {
	return runner.Hello{RunnerID: events.Ulid(id), Version: "test", Slots: slots, Labels: []project.Label{},
		Facts: runner.Facts{Os: "linux", Arch: "amd64", Cpus: 1, MemoryMiB: 1, Tools: runner.FactsTools{}}}
}

func spec() runner.TaskSpec {
	return runner.TaskSpec{AgentID: "coder", Prompt: "Fix it.", ProjectVersion: 1,
		Model:   sidecar.Model{Kind: sidecar.ModelKindScripted, Script: []sidecar.ModelScriptElem{{}}},
		Project: project.ProjectSpec{Project: "web", Owner: "acme", Repo: "https://example.com/r.git"}}
}

func delta(text string) events.Body {
	raw, err := json.Marshal(events.Delta{MessageID: "m", Delta: text})
	if err != nil {
		panic(err)
	}
	return events.Body{TS: epoch, Type: events.EventTypeTextDelta, Data: raw}
}

// client runs a Client and returns the calls of its Executor and what Run returns.
func client(t *testing.T, cfg hubclient.Config) (calls executor, ended <-chan error, stop func()) {
	t.Helper()
	calls = make(executor, 10)
	cfg.Executor = calls
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	c, err := hubclient.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	t.Cleanup(cancel)
	return calls, done, cancel
}

// move advances the clock step by step until stop is called.
func move(fake *clock.Fake, step time.Duration) (stop func()) {
	end, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		for {
			select {
			case <-end:
				return
			case <-time.After(time.Millisecond):
				fake.Advance(step)
			}
		}
	}()
	return func() { close(end); <-ended }
}

// With the real Hub: a task runs, its events and result arrive, a cancelled one
// stops, and a lease survives a restart of the Hub.
func TestAgainstTheHub(t *testing.T) {
	ctx := context.Background()
	fake := clock.NewFake(epoch)
	path := filepath.Join(t.TempDir(), "hub.db")
	srv := httptest.NewUnstartedServer(nil)
	address := srv.Listener.Addr().String()
	var db *store.Store
	var h *hub.Hub
	boot := func() (stop func()) {
		var err error
		if db, err = store.Open(ctx, path, fake); err != nil {
			t.Fatal(err)
		}
		h, err = hub.New(ctx, hub.Config{Store: db, Clock: fake, Logger: slog.New(slog.DiscardHandler),
			Heartbeat: 20 * time.Minute, // so that moving the clock by seconds ends no lease
			Match:     func(runner.TaskSpec, hub.Runner) hub.Refusal { return hub.Refusal{} }})
		if err != nil {
			t.Fatal(err)
		}
		runCtx, cancel := context.WithCancel(ctx)
		var wg sync.WaitGroup
		wg.Go(func() {
			if err := h.Run(runCtx); err != nil {
				t.Error(err)
			}
		})
		srv.Config.Handler = h.Handler()
		srv.Start()
		return func() {
			cancel()
			wg.Wait()
			srv.Close()
			if err := db.Close(); err != nil {
				t.Error(err)
			}
		}
	}
	until := func(id string, want events.TaskState) store.Task {
		t.Helper()
		for {
			changed := db.Changed()
			task, err := db.Task(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if task.State == want {
				return task
			}
			get(t, changed, fmt.Sprintf("%s, task is %s", want, task.State))
		}
	}
	create := func() string {
		t.Helper()
		s := spec()
		if _, _, err := h.ApplyProject(ctx, s.Project, "laptop", ""); err != nil {
			t.Fatal(err)
		}
		task, err := h.CreateTask(ctx, api.NewTask{Project: s.Project.Project, AgentID: s.AgentID, Model: s.Model, Prompt: s.Prompt}, store.UserStarted)
		if err != nil {
			t.Fatal(err)
		}
		return task.ID
	}
	stopHub := boot()
	id, token, err := auth.NewRunner(ctx, db, "a", store.Trust{Isolation: project.RunnerIsolationSandbox})
	if err != nil {
		t.Fatal(err)
	}
	calls, ended, stop := client(t, hubclient.Config{URL: "http://" + address, Token: token, Hello: hello(id, 1), Clock: fake})

	first := create()
	run := get(t, calls, "call")
	if run.task.ID != first || run.task.Attempt != 1 || run.task.Spec.Prompt != "Fix it." {
		t.Errorf("task is %+v", run.task)
	}
	for i := range 20 {
		if err := run.emit(delta(fmt.Sprint(i))); err != nil {
			t.Fatal(err)
		}
	}
	if err := run.emit(events.Body{TS: epoch, Type: events.EventTypeTextDelta, Data: json.RawMessage(`{}`)}); err == nil {
		t.Error("emit took an event that the schema forbids")
	}
	for typ, data := range map[events.EventType]string{
		events.EventTypeTaskState:        `{"state":"done"}`,
		events.EventTypePluginState:      `{"pluginId":"slack","version":"1.2.0","state":"crashed"}`,
		events.EventTypeApprovalResolved: `{"approvalId":"01JF8Z5Y0Q4M3V7K2N6P9R1T3Y","decision":"approve","by":"user"}`,
		events.EventTypeProjectChanged:   `{"projectId":"web","version":1,"author":"user","reason":"approved","diff":""}`,
	} {
		if err := run.emit(events.Body{TS: epoch, Type: typ, Data: json.RawMessage(data)}); err == nil || !strings.Contains(err.Error(), "may not write "+string(typ)) {
			t.Errorf("emit answered %v for %s, which only the Hub writes", err, typ)
		}
	}
	until(first, events.TaskStateRunning)

	// The Hub goes away, the task goes on, and the Hub comes back.
	stopHub()
	if err := run.emit(delta("while the Hub was down")); err != nil {
		t.Fatal(err)
	}
	run.end(hubclient.Result{Status: runner.TaskDoneStatusDone, Summary: "Fixed.", Artifacts: []string{"branch:x"}}, nil)
	ln := httptest.NewUnstartedServer(nil)
	if err := ln.Listener.Close(); err != nil {
		t.Fatal(err)
	}
	if ln.Listener, err = listen(address); err != nil {
		t.Fatal(err)
	}
	srv = ln
	stopHub = boot()
	defer func() { stopHub() }()
	dialled := move(fake, time.Second) // the client waits before it dials again
	if task := until(first, events.TaskStateDone); task.Summary != "Fixed." || task.Attempts != 1 || len(task.Artifacts) != 1 {
		t.Errorf("task is %+v", task)
	}
	dialled()
	entries, err := db.EventsAfter(ctx, 0, []string{"task/" + first}, 100)
	if err != nil || len(entries) != 21 {
		t.Fatalf("%d events, %v, want 21", len(entries), err)
	}
	for i, e := range entries {
		if e.Event.Seq != i+1 {
			t.Errorf("event %d has seq %d", i, e.Event.Seq)
		}
	}

	second := create()
	run = get(t, calls, "call")
	if err := h.CancelTask(ctx, second); err != nil {
		t.Fatal(err)
	}
	get(t, run.ctx.Done(), "cancel")
	if !errors.Is(context.Cause(run.ctx), hubclient.ErrCancelled) {
		t.Errorf("cause is %v", context.Cause(run.ctx))
	}
	run.end(hubclient.Result{}, errors.New("stopped half way"))
	if task := until(second, events.TaskStateCancelled); task.Summary != "stopped half way" {
		t.Errorf("task is %+v", task)
	}

	if err := db.Revoke(ctx, auth.Runner, "a"); err != nil {
		t.Fatal(err)
	}
	defer move(fake, 20*time.Minute)() // the next heartbeat meets the revoked token
	if err := get(t, ended, "end of Run"); err == nil || !strings.Contains(err.Error(), "refuses this runner") {
		t.Errorf("Run returned %v after the token was revoked", err)
	}
	stop()
}

// fakeHub lets a test send any message and break the connection at any point.
type fakeHub struct {
	t     *testing.T
	url   string
	conns chan *peer
}

type peer struct {
	t        *testing.T
	ws       *websocket.Conn
	protocol string
}

func newFakeHub(t *testing.T) *fakeHub {
	return newFakeHubWith(t, runnerproto.Subprotocols...)
}

// newFakeHubWith serves only the given subprotocols, in preference order.
func newFakeHubWith(t *testing.T, protocols ...string) *fakeHub {
	f := &fakeHub{t: t, conns: make(chan *peer, 10)}
	end := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: protocols})
		if err != nil {
			t.Error(err)
			return
		}
		f.conns <- &peer{t, ws, ws.Subprotocol()}
		<-end
		_ = ws.CloseNow()
	}))
	f.url = srv.URL
	t.Cleanup(func() { close(end); srv.Close() })
	return f
}

// welcome takes the next connection up to the welcome.
func (f *fakeHub) welcome() *peer {
	f.t.Helper()
	p := get(f.t, f.conns, "connection")
	expect[runner.Hello](p)
	p.send(runner.Welcome{Config: runner.Config{HeartbeatMs: 5000, Slots: 1}})
	return p
}

func (p *peer) send(data any) {
	p.t.Helper()
	raw, err := runnerproto.Encode(data)
	if err != nil {
		p.t.Fatal(err)
	}
	if err := p.ws.Write(context.Background(), websocket.MessageText, raw); err != nil {
		p.t.Fatal(err)
	}
}

// expect reads the next message, which must be a T.
// read returns the client's next message, for example a *runner.LeaseAccept.
func (p *peer) read() any {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	_, raw, err := p.ws.Read(ctx)
	if err != nil {
		p.t.Fatal(err)
	}
	data, err := runnerproto.Decode(raw)
	if err != nil {
		p.t.Fatal(err)
	}
	return data
}

func expect[T any](p *peer) T {
	p.t.Helper()
	data := p.read()
	got, ok := data.(*T)
	if !ok {
		p.t.Fatalf("got %T %+v, want %T", data, data, *new(T))
	}
	return *got
}

func (p *peer) offer(task events.Ulid, lastSeq int) events.Ulid {
	lease := newID()
	p.send(runner.LeaseOffer{TaskID: task, LeaseID: lease, Attempt: 1, LeaseTtlMs: 15000, LastSeq: lastSeq, Spec: spec()})
	return lease
}

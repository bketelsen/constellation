package store_test

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
)

const ttl = 15 * time.Second

// leased is a store with one task, offered to one runner for ttl.
type leased struct {
	*store.Store
	t                    *testing.T
	clock                *clock.Fake
	path                 string
	task, runner, stream string
	lease                events.Ulid
}

func lease(t *testing.T) *leased {
	t.Helper()
	l := &leased{t: t, clock: clock.NewFake(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)), runner: ulid.Make().String()}
	var err error
	l.path = filepath.Join(t.TempDir(), "hub.db")
	l.Store, err = store.Open(ctx, l.path, l.clock)
	l.ok(err)
	t.Cleanup(func() { l.ok(l.Close()) })
	l.ok(l.AddToken(ctx, store.Token{ID: l.runner, Kind: "runner", Name: "a", Hash: []byte("h")}, &store.Trust{Isolation: project.RunnerIsolationSandbox}))
	task, err := create(l.Store)
	l.ok(err)
	l.task, l.stream = task.ID, "task/"+task.ID
	offer, err := l.Lease(ctx, l.task, 1, l.runner, l.until())
	l.ok(err)
	l.lease = offer.LeaseID
	return l
}

func (l *leased) ok(err error) {
	l.t.Helper()
	if err != nil {
		l.t.Fatal(err)
	}
}

func (l *leased) until() time.Time { return l.clock.Now().Add(ttl) }

func (l *leased) accept() error {
	_, err := l.Accept(ctx, l.runner, string(l.lease), l.until())
	return err
}

func (l *leased) reject() error {
	_, err := l.Reject(ctx, l.runner, string(l.lease), "busy")
	return err
}

func (l *leased) heartbeat() error {
	lost, _, err := l.Heartbeat(ctx, l.runner, []events.Ulid{l.lease}, l.until())
	if slices.Equal(lost, []events.Ulid{l.lease}) {
		return store.ErrLeaseLost
	}
	return err
}

func (l *leased) event(ev events.Event) error {
	return l.AppendTaskEvent(ctx, l.runner, string(l.lease), &ev)
}

func (l *leased) finish() error {
	return l.Finish(ctx, l.runner, &runner.TaskDone{LeaseID: l.lease, Status: runner.TaskDoneStatusDone, Summary: "ok"})
}

// The limit of a plan belongs to the provider of the task, for a time within bounds, and
// stays after a restart.
func TestLimits(t *testing.T) {
	for name, tc := range map[string]struct {
		model  sidecar.Model
		status runner.TaskDoneStatus
		ms     *int
		pause  time.Duration
	}{
		"a vendor's program":   {sidecar.Model{Kind: sidecar.ModelKindClaude, ID: new("opus")}, "failed", new(3600_000), time.Hour},
		"a provider of pi":     {sidecar.Model{Kind: sidecar.ModelKindPi, Provider: new("claude"), ID: new("m")}, "failed", new(3600_000), time.Hour},
		"a moment":             {sidecar.Model{Kind: sidecar.ModelKindClaude, ID: new("opus")}, "failed", new(1), time.Minute},
		"a week":               {sidecar.Model{Kind: sidecar.ModelKindClaude, ID: new("opus")}, "failed", new(7 * 24 * 3600_000), 6 * time.Hour},
		"the longest time":     {sidecar.Model{Kind: sidecar.ModelKindClaude, ID: new("opus")}, "failed", new(1<<53 - 1), 6 * time.Hour},
		"a model without one":  {sidecar.Model{Kind: sidecar.ModelKindScripted, Script: []sidecar.ModelScriptElem{}}, "failed", new(3600_000), 0},
		"a task that is done":  {sidecar.Model{Kind: sidecar.ModelKindClaude, ID: new("opus")}, "done", new(3600_000), 0},
		"a failure without it": {sidecar.Model{Kind: sidecar.ModelKindClaude, ID: new("opus")}, "failed", nil, 0},
	} {
		l := lease(t)
		task, err := l.CreateTask(ctx, api.NewTask{AgentID: "coder", Project: "web", Prompt: "go", Model: tc.model}, store.UserStarted)
		l.ok(err)
		offer, err := l.Lease(ctx, task.ID, task.Spec.ProjectVersion, l.runner, l.until())
		l.ok(err)
		for range 2 { // the runner sends it again when it has not seen the answer
			l.ok(l.Finish(ctx, l.runner, &runner.TaskDone{LeaseID: offer.LeaseID, Status: tc.status, Artifacts: []string{}, LimitedForMs: tc.ms}))
		}
		task, err = l.Task(ctx, task.ID)
		l.ok(err)
		board, err := l.Board(ctx)
		l.ok(err)
		if got := board.Usage.Paused["claude"]; task.Limited != (tc.pause > 0) || tc.pause == 0 && len(board.Usage.Paused) > 0 || tc.pause > 0 && !got.Equal(l.clock.Now().Add(tc.pause)) {
			t.Errorf("%s: limited %v, paused %v", name, task.Limited, board.Usage.Paused)
		}
		if tc.pause > 0 {
			// The scheduler may have looked before the pause, and a restart does not end it.
			next, err := l.CreateTask(ctx, api.NewTask{AgentID: "coder", Project: "web", Prompt: "go", Model: tc.model}, store.UserStarted)
			l.ok(err)
			l.ok(l.Close())
			l.Store, err = store.Open(ctx, l.path, l.clock)
			l.ok(err)
			if _, err := l.Lease(ctx, next.ID, next.Spec.ProjectVersion, l.runner, l.until()); !errors.Is(err, store.ErrNotQueued) {
				t.Errorf("%s: a paused provider got a task: %v", name, err)
			}
		}
		l.clock.Advance(tc.pause)
		if paused, err := l.Pauses(ctx); err != nil || len(paused) != 0 {
			t.Errorf("%s: still paused %v, %v", name, paused, err)
		}
	}
}

// log returns the events of the task as "stream type data".
func (l *leased) log() (out []string) {
	l.t.Helper()
	entries, err := l.EventsAfter(ctx, 0, nil, 1000)
	l.ok(err)
	for _, e := range entries {
		out = append(out, e.Event.Stream+" "+string(e.Event.Type)+" "+string(e.Event.Data))
	}
	return out
}

// states returns the states that the log tells, each with its reason.
func (l *leased) states() (out []string) {
	l.t.Helper()
	entries, err := l.EventsAfter(ctx, 0, []string{"task-state/" + l.task}, 1000)
	l.ok(err)
	for _, e := range entries {
		var c events.TaskStateChange
		l.ok(json.Unmarshal(e.Event.Data, &c))
		text := string(c.State)
		if c.Reason != nil {
			text += " (" + *c.Reason + ")"
		}
		out = append(out, text)
	}
	return out
}

func (l *leased) row() store.Task {
	l.t.Helper()
	task, err := l.Task(ctx, l.task)
	l.ok(err)
	return task
}

func (l *leased) wantStates(want ...string) {
	l.t.Helper()
	if got := l.states(); !slices.Equal(got, want) {
		l.t.Errorf("states\n got %q\nwant %q", got, want)
	}
}

func event(stream string, seq int, typ events.EventType, data string) events.Event {
	return events.Event{ID: events.Ulid(ulid.Make().String()), Seq: seq, Stream: stream, TS: time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC), Type: typ, Data: json.RawMessage(data)}
}

func delta(stream string, seq int) events.Event {
	return event(stream, seq, events.EventTypeTextDelta, `{"messageId":"m","delta":"x"}`)
}

// Only the Hub says in which state a task is, on whichever stream.
// The scheduler can be faster than the engine, which ends a step when its time is over.
func TestNoLeaseAfterTheTimeOfAStep(t *testing.T) {
	l := lease(t)
	_, _, err := l.ApplyProject(ctx, project.ProjectSpec{Project: "web", Owner: "acme", Repo: "https://github.com/acme/web.git"}, "test", "test")
	l.ok(err)
	d, _, err := l.Admit(ctx, store.Approval{Key: "1", By: "me", Project: "web", Repo: "acme/web", Issue: 7, Title: "Slow", Body: "Fast."}, l.until())
	l.ok(err)
	d.State, d.WaitsFor, d.Reason = events.DeliveryStateStateCoding, events.DeliveryStateWaitsForTask, "the coder"
	d, err = l.SaveDelivery(ctx, store.DeliveryChange{Delivery: d, Task: step(d)})
	l.ok(err)
	task, err := l.Task(ctx, d.TaskID)
	l.ok(err)
	l.clock.Advance(ttl)
	if _, err := l.Lease(ctx, task.ID, task.Spec.ProjectVersion, l.runner, l.until()); !errors.Is(err, store.ErrNotQueued) {
		t.Errorf("a lease when the time is over: %v", err)
	}
	d.Until = l.until()
	_, err = l.SaveDelivery(ctx, store.DeliveryChange{Delivery: d})
	l.ok(err)
	_, err = l.Lease(ctx, task.ID, task.Spec.ProjectVersion, l.runner, l.until())
	l.ok(err)
}

func TestRunnerCannotReportTaskStates(t *testing.T) {
	l := lease(t)
	l.ok(l.accept())
	stored := delta(l.stream, 1)
	l.ok(l.event(stored))
	before := l.log()

	const done = `{"state":"done"}`
	repeat := event(l.stream, 1, events.EventTypeTaskState, done)
	repeat.ID = stored.ID
	for name, ev := range map[string]events.Event{
		"a state on its own stream":         event(l.stream, 2, events.EventTypeTaskState, done),
		"a state as a repeat":               repeat,
		"a state on the Hub's stream":       event("task-state/"+l.task, 4, events.EventTypeTaskState, done),
		"another event on the Hub's stream": delta("task-state/"+l.task, 4),
		"a state on a thread":               event("thread/1", 1, events.EventTypeTaskState, done),
	} {
		if err := l.event(ev); !errors.Is(err, store.ErrBadEvent) {
			t.Errorf("%s: got %v, want %v", name, err, store.ErrBadEvent)
		}
	}
	if got := l.log(); !slices.Equal(got, before) {
		t.Errorf("log\n got %q\nwant %q", got, before)
	}

	// A refused event takes no seq, and the Hub goes on to report the states.
	l.ok(l.event(delta(l.stream, 2)))
	l.ok(l.finish())
	l.wantStates("queued", "leased", "running", "done")
}

// A type that is not in this list is refused, so one that is new in the schema
// stays refused until somebody lets runners write it on purpose.
func TestRunnerWritesOnlyListedTypes(t *testing.T) {
	listed := []string{
		"turn.started", "turn.finished",
		"text.delta", "thinking.delta", "message.completed",
		"tool.started", "tool.output", "tool.finished",
	}
	var examples struct {
		Valid []struct{ Value events.Body }
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "schema", "testdata", "events.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &examples); err != nil {
		t.Fatal(err)
	}
	data := map[string]string{}
	for _, e := range examples.Valid {
		data[string(e.Value.Type)] = string(e.Value.Data)
	}

	l := lease(t)
	l.ok(l.accept())
	stored := delta(l.stream, 1)
	l.ok(l.event(stored))
	seq := 2
	for _, typ := range slices.Sorted(maps.Keys(events.DataTypes)) {
		if data[typ] == "" {
			t.Errorf("%s has no example in schema/testdata/events.json", typ)
		}
		next, before := event(l.stream, seq, events.EventType(typ), data[typ]), l.log()
		if slices.Contains(listed, typ) {
			if err := l.event(next); err != nil {
				t.Errorf("%s: %v, want it stored", typ, err)
				continue
			}
			seq++
			if got, want := l.log(), append(before, l.stream+" "+typ+" "+data[typ]); !slices.Equal(got, want) {
				t.Errorf("%s: log\n got %q\nwant %q", typ, got, want)
			}
			continue
		}
		repeat := next
		repeat.ID, repeat.Seq = stored.ID, stored.Seq
		for name, ev := range map[string]events.Event{"as the next event": next, "as a repeat": repeat} {
			if err := l.event(ev); !errors.Is(err, store.ErrBadEvent) {
				t.Errorf("%s %s: got %v, want %v", typ, name, err, store.ErrBadEvent)
			}
		}
		if got := l.log(); !slices.Equal(got, before) {
			t.Errorf("%s left something in the log\n got %q\nwant %q", typ, got, before)
			seq++ // so that the types after it are tested too
		}
	}
}

// From the moment a lease ends, every message about it gets the answer for a
// lost one, also before Expire has taken the task back.
func TestOverdueLeaseIsLost(t *testing.T) {
	accepted := func(l *leased) { l.ok(l.accept()) }
	var stored events.Event
	for name, tc := range map[string]struct {
		before func(*leased)
		do     func(*leased) error
	}{
		"accept":       {func(*leased) {}, (*leased).accept},
		"reject":       {func(*leased) {}, (*leased).reject},
		"accept again": {accepted, (*leased).accept},
		"heartbeat":    {accepted, (*leased).heartbeat},
		"event":        {accepted, func(l *leased) error { return l.event(delta(l.stream, 1)) }},
		"event again": {func(l *leased) { l.ok(l.accept()); stored = delta(l.stream, 1); l.ok(l.event(stored)) },
			func(l *leased) error { return l.event(stored) }},
		"tool call":   {accepted, func(l *leased) error { return l.CheckLease(ctx, l.runner, string(l.lease)) }},
		"leased step": {accepted, func(l *leased) error { _, err := l.LeasedStep(ctx, l.runner, string(l.lease)); return err }},
		"finish":      {accepted, (*leased).finish},
	} {
		t.Run(name, func(t *testing.T) {
			l := lease(t)
			tc.before(l)
			l.clock.Advance(ttl - time.Millisecond)
			if expired, err := l.Expire(ctx, 3); err != nil || len(expired) > 0 {
				t.Fatalf("the sweep took %v, %v before the end of the lease", expired, err)
			}
			if err := tc.do(l); err != nil {
				t.Fatalf("just before the end: %v", err)
			}

			l = lease(t)
			tc.before(l)
			l.clock.Advance(ttl)
			row, log := l.row(), l.log()
			if err := tc.do(l); !errors.Is(err, store.ErrLeaseLost) {
				t.Errorf("at the end: got %v, want %v", err, store.ErrLeaseLost)
			}
			if got := l.row(); !reflect.DeepEqual(got, row) || !slices.Equal(l.log(), log) {
				t.Errorf("a refused message changed the task: %+v, log %q", got, l.log())
			}
			for i, want := range [][]string{{l.task}, nil} {
				if expired, err := l.Expire(ctx, 3); err != nil || !slices.Equal(expired, want) {
					t.Errorf("sweep %d took %v, %v, want %v", i+1, expired, err, want)
				}
			}
			if err := tc.do(l); !errors.Is(err, store.ErrLeaseLost) {
				t.Errorf("after the sweep: got %v, want %v", err, store.ErrLeaseLost)
			}
			if got := l.row(); got.State != events.TaskStateQueued || got.Attempts != 1 {
				t.Errorf("task is %+v", got)
			}
			if got := l.states(); got[len(got)-1] != "queued (lease 1 of 3 lost)" || got[len(got)-2] == got[len(got)-1] {
				t.Errorf("states are %q", got)
			}
		})
	}
}

func TestOverdueTaskEndsOnce(t *testing.T) {
	for name, tc := range map[string]struct {
		cancel      bool
		maxAttempts int
		want        string
	}{
		"the last attempt": {false, 1, "failed (lease 1 of 1 lost)"},
		"cancelled":        {true, 3, "cancelled (lease 1 of 3 lost)"},
	} {
		t.Run(name, func(t *testing.T) {
			l := lease(t)
			l.ok(l.accept())
			if tc.cancel {
				_, _, err := l.Cancel(ctx, l.task)
				l.ok(err)
			}
			l.clock.Advance(ttl)
			for range 2 {
				if err := l.finish(); !errors.Is(err, store.ErrLeaseLost) {
					t.Errorf("finish: got %v, want %v", err, store.ErrLeaseLost)
				}
				_, err := l.Expire(ctx, tc.maxAttempts)
				l.ok(err)
			}
			l.wantStates("queued", "leased", "running", tc.want)
		})
	}
}

// A Hub that starts gives the leases time, also those that ended while it was
// down.
func TestFreshPeriodAfterRestart(t *testing.T) {
	l := lease(t)
	l.ok(l.accept())
	l.clock.Advance(10 * ttl)
	l.ok(l.ExtendLeases(ctx, l.until()))
	l.clock.Advance(ttl - time.Millisecond)
	l.ok(l.heartbeat())
	l.clock.Advance(ttl)
	if err := l.heartbeat(); !errors.Is(err, store.ErrLeaseLost) {
		t.Errorf("after the fresh period: got %v, want %v", err, store.ErrLeaseLost)
	}
}

// The lease of a finished task has no end: the runner may repeat what the Hub
// has stored until it reads the answer.
func TestRepeatsAfterTheResult(t *testing.T) {
	l := lease(t)
	l.ok(l.accept())
	ev := delta(l.stream, 1)
	l.ok(l.event(ev))
	l.ok(l.finish())
	l.clock.Advance(10 * ttl)
	for _, err := range []error{l.accept(), l.heartbeat(), l.event(ev), l.finish()} {
		l.ok(err)
	}
	l.wantStates("queued", "leased", "running", "done")
}

// A batch of events is one transaction: all are stored, a repeat changes
// nothing, and a bad event in the batch rolls the whole batch back.
func TestAppendTaskEventsIsAtomic(t *testing.T) {
	l := lease(t)
	l.ok(l.accept())
	first, second := delta(l.stream, 1), delta(l.stream, 2)
	l.ok(l.AppendTaskEvents(ctx, l.runner, string(l.lease), []events.Event{first, second}))
	if got := l.log(); !slices.Contains(got, l.stream+" text.delta "+string(first.Data)) ||
		!slices.Contains(got, l.stream+" text.delta "+string(second.Data)) {
		t.Fatalf("batch was not stored: %q", got)
	}
	l.ok(l.AppendTaskEvents(ctx, l.runner, string(l.lease), []events.Event{first, second}))

	before := l.log()
	third, bad := delta(l.stream, 3), delta(l.stream, 5)
	if err := l.AppendTaskEvents(ctx, l.runner, string(l.lease), []events.Event{third, bad}); !errors.Is(err, store.ErrBadEvent) {
		t.Fatalf("bad batch: got %v, want %v", err, store.ErrBadEvent)
	}
	if got := l.log(); !slices.Equal(got, before) {
		t.Errorf("a refused batch left events:\n got %q\nwant %q", got, before)
	}
	l.ok(l.AppendTaskEvents(ctx, l.runner, string(l.lease), []events.Event{third}))
	want := append(before, l.stream+" text.delta "+string(third.Data))
	if got := l.log(); !slices.Equal(got, want) {
		t.Errorf("after the valid third event:\n got %q\nwant %q", got, want)
	}
}

// A task that has ended is not being cancelled, though the column stays set for the leases:
// the summary of the list and of the cancel says so.
func TestSummaryOfEndedTaskIsNotCancelling(t *testing.T) {
	l := lease(t)
	l.ok(l.accept())
	_, _, err := l.Cancel(ctx, l.task)
	l.ok(err)
	if got, _, err := l.TaskSummary(ctx, l.task); err != nil || !got.Cancelling || got.State != events.TaskStateRunning {
		t.Fatalf("while the runner stops: %+v, %v", got, err)
	}
	l.ok(l.Finish(ctx, l.runner, &runner.TaskDone{LeaseID: l.lease, Status: runner.TaskDoneStatusCancelled, Artifacts: []string{}}))
	got, _, err := l.TaskSummary(ctx, l.task)
	if err != nil || got.State != events.TaskStateCancelled || got.Cancelling {
		t.Errorf("after the runner confirms: %+v, %v", got, err)
	}
}

// A drain that starts after the scheduler read the board still stops the lease: the lease checks
// the drain in its own transaction.
func TestNoLeaseAfterADrainStartedLate(t *testing.T) {
	l := lease(t)
	task, err := create(l.Store)
	l.ok(err)
	_, err = l.StartDrain(ctx, "update", time.Hour)
	l.ok(err)
	if _, err := l.Lease(ctx, task.ID, task.Spec.ProjectVersion, l.runner, l.until()); !errors.Is(err, store.ErrNotQueued) {
		t.Fatalf("lease during a drain: %v, want ErrNotQueued", err)
	}
	l.clock.Advance(time.Hour)
	if _, err := l.Lease(ctx, task.ID, task.Spec.ProjectVersion, l.runner, l.until()); err != nil {
		t.Fatalf("lease after the drain: %v", err)
	}
}

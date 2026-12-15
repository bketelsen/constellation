package hub_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

func TestDeadRunnersTaskIsRequeuedAndItsLateResultRefused(t *testing.T) {
	f := start(t, hub.Limits{Global: 1})
	a := f.connected("a", 1)
	task := f.create(spec("acme", "web"))
	old := a.accept(task)
	if old.Attempt != 1 || old.LastSeq != 0 || old.LeaseTtlMs != 15000 {
		t.Errorf("first offer is %+v", old)
	}
	a.send(runner.TaskEvent{LeaseID: old.LeaseID, Event: delta(task, 1, "from a")})
	expect[runner.EventAck](a)
	f.ok(a.ws.CloseNow())

	b := f.connected("b", 1)
	f.pass(ttl-beat, map[*machine][]events.Ulid{b: nil}) // the lease is still good
	if got := f.task(task); got.State != events.TaskStateRunning {
		t.Fatalf("state is %s before the lease ended", got.State)
	}
	f.clock.Advance(beat)
	offer := b.accept(task)
	if offer.Attempt != 2 || offer.LastSeq != 1 || offer.LeaseID == old.LeaseID {
		t.Errorf("second offer is %+v", offer)
	}
	f.wantStates(task, "queued", "leased", "running", "queued (lease 1 of 3 lost)", "leased", "running")

	// The old runner comes back, after the task went to another.
	a.connect()
	a.send(runner.LeaseAccept{LeaseID: old.LeaseID})
	expect[runner.LeaseLost](a)
	a.send(runner.TaskEvent{LeaseID: old.LeaseID, Event: delta(task, 2, "late")})
	expect[runner.LeaseLost](a)
	a.send(runner.TaskDone{LeaseID: old.LeaseID, Status: runner.TaskDoneStatusDone, Summary: "late", Artifacts: []string{}})
	expect[runner.LeaseLost](a)
	// Nor can it speak for the new lease.
	a.send(runner.TaskDone{LeaseID: offer.LeaseID, Status: runner.TaskDoneStatusDone, Summary: "stolen", Artifacts: []string{}})
	expect[runner.LeaseLost](a)
	if got := f.task(task); got.State != events.TaskStateRunning || got.RunnerID != b.id {
		t.Fatalf("a late result changed the task: %+v", got)
	}

	b.send(runner.TaskEvent{LeaseID: offer.LeaseID, Event: delta(task, 2, "from b")})
	expect[runner.EventAck](b)
	b.finish(offer.LeaseID, "from b")
	if got := f.task(task); got.State != events.TaskStateDone || got.Summary != "from b" || got.Attempts != 2 {
		t.Errorf("task is %+v", got)
	}
}

func TestHeartbeatsKeepALeaseAlive(t *testing.T) {
	f := start(t, hub.Limits{})
	m := f.connected("a", 2)
	kept, forgotten := f.create(spec("acme", "web")), f.create(spec("acme", "api"))
	lease := m.accept(kept).LeaseID
	lost := m.accept(forgotten).LeaseID

	// The runner is alive, and so is only the lease that its heartbeats name.
	for range 2 {
		f.pass(beat, map[*machine][]events.Ulid{m: {lease}})
	}
	f.clock.Advance(beat)
	offer := m.accept(forgotten)
	if offer.Attempt != 2 {
		t.Errorf("attempt is %d, want 2", offer.Attempt)
	}
	m.send(runner.Heartbeat{Leases: []events.Ulid{lost, lease, offer.LeaseID}})
	if got := expect[runner.LeaseLost](m); got.LeaseID != lost {
		t.Errorf("lost %s, want %s", got.LeaseID, lost)
	}
	f.pass(20*ttl, map[*machine][]events.Ulid{m: {lease, offer.LeaseID}})
	f.wantStates(kept, "queued", "leased", "running")
	m.finish(lease, "")
}

// A lease ends at its time, not when the scheduler next looks.
func TestOverdueLeaseIsLostBeforeTheSweep(t *testing.T) {
	f := start(t, hub.Limits{})
	m := f.connected("a", 1)
	task := f.create(spec("acme", "web"))
	lease := m.accept(task).LeaseID
	stored := delta(task, 1, "one")
	m.send(runner.TaskEvent{LeaseID: lease, Event: stored})
	expect[runner.EventAck](m)
	f.stop()
	m.expectClosed("")
	f.clock.Advance(10 * ttl)

	// The Hub is back and has extended the lease before it answers anyone.
	run := f.open()
	m.connect()
	m.send(runner.Heartbeat{Leases: []events.Ulid{lease}})
	m.quiet()

	f.clock.Advance(ttl)
	for _, message := range []any{
		runner.Heartbeat{Leases: []events.Ulid{lease}},
		runner.LeaseAccept{LeaseID: lease},
		runner.LeaseReject{LeaseID: lease, Reason: "busy"},
		runner.TaskEvent{LeaseID: lease, Event: stored},
		runner.TaskEvent{LeaseID: lease, Event: delta(task, 2, "late")},
		runner.ToolCall{LeaseID: lease, CallID: "c", Name: "n", Args: runner.ToolCallArgs{}},
		runner.TaskDone{LeaseID: lease, Status: runner.TaskDoneStatusDone, Summary: "late", Artifacts: []string{}},
	} {
		m.send(message)
		if got := expect[runner.LeaseLost](m); got.LeaseID != lease {
			t.Errorf("%T: lost %s, want %s", message, got.LeaseID, lease)
		}
	}
	f.wantStates(task, "queued", "leased", "running")

	run()
	offer := m.accept(task)
	if offer.Attempt != 2 || offer.LastSeq != 1 {
		t.Errorf("next offer is %+v", offer)
	}
	m.finish(offer.LeaseID, "ok")
	f.wantStates(task, "queued", "leased", "running", "queued (lease 1 of 3 lost)", "leased", "running", "done")
}

func TestSilentRunnerIsDropped(t *testing.T) {
	f := start(t, hub.Limits{})
	m := f.connected("a", 1)
	task := f.create(spec("acme", "web"))
	m.accept(task)
	f.clock.Advance(ttl) // the connection is open, but nothing comes
	m.expectClosed("")
	f.until("queued again", func() bool { return f.task(task).Reason == "no runner connected" })
	m.connect()
	m.accept(task)
}

func TestTaskThatLosesEveryLeaseFails(t *testing.T) {
	f := start(t, hub.Limits{}, func(cfg *hub.Config) { cfg.MaxAttempts = 2 })
	m := f.connected("a", 1)
	task := f.create(spec("acme", "web"))
	for range 2 {
		m.accept(task)
		f.clock.Advance(ttl)
		m.expectClosed("")
		m.connect()
	}
	f.untilState(task, events.TaskStateFailed, "lease 2 of 2 lost")
	m.quiet()
}

func TestRunnerReconnectsAndGoesOn(t *testing.T) {
	f := start(t, hub.Limits{})
	m := f.connected("a", 1)
	task := f.create(spec("acme", "web"))
	lease := m.accept(task).LeaseID
	first, second := delta(task, 1, "one"), delta(task, 2, "two")
	m.send(runner.TaskEvent{LeaseID: lease, Event: first})
	expect[runner.EventAck](m)

	// The runner did not see the ack, so it sends all again. The new connection
	// takes over although the old one never closed.
	old := *m
	m.connect()
	old.expectClosed("")
	m.send(runner.LeaseAccept{LeaseID: lease})
	for i, ev := range []events.Event{first, second, second} {
		m.send(runner.TaskEvent{LeaseID: lease, Event: ev})
		if got := expect[runner.EventAck](m); got.Seq != ev.Seq {
			t.Errorf("event %d: ack %d, want %d", i, got.Seq, ev.Seq)
		}
	}
	f.pass(2*ttl, map[*machine][]events.Ulid{m: {lease}})
	m.finish(lease, "ok")
	// A repeated result, and an event that was stored before it, are no error.
	m.finish(lease, "again")
	m.send(runner.TaskEvent{LeaseID: lease, Event: second})
	expect[runner.EventAck](m)
	m.send(runner.TaskEvent{LeaseID: lease, Event: delta(task, 3, "after the end")})
	expect[runner.LeaseLost](m)

	f.wantStates(task, "queued", "leased", "running", "done")
	entries, err := f.db.EventsAfter(context.Background(), 0, []string{"task/" + task}, 10)
	f.ok(err)
	if len(entries) != 2 || entries[0].Event.ID != first.ID || entries[1].Event.ID != second.ID {
		t.Errorf("stored %+v", entries)
	}
	if got := f.task(task); got.Summary != "ok" {
		t.Errorf("summary is %q", got.Summary)
	}
}

func TestHubRestartKeepsTasksAndLeases(t *testing.T) {
	f := start(t, hub.Limits{Global: 2})
	a, b := f.connected("a", 1), f.connected("b", 1)
	onA := f.create(spec("acme", "web"))
	lease := a.accept(onA).LeaseID
	onB := f.create(spec("acme", "api"))
	b.accept(onB)
	waiting := f.create(spec("acme", "docs"))
	f.untilState(waiting, events.TaskStateQueued, "global slot full")

	f.stop()
	a.expectClosed("")
	f.clock.Advance(10 * ttl) // longer than any lease
	f.boot()

	// The running tasks still hold their slots, and their runners get one lease
	// time to come back.
	a.connect()
	f.pass(ttl-beat, map[*machine][]events.Ulid{a: {lease}})
	for _, id := range []string{onA, onB} {
		if got := f.task(id); got.State != events.TaskStateRunning || got.Attempts != 1 {
			t.Fatalf("after the restart: %+v", got)
		}
	}
	a.quiet()
	a.finish(lease, "survived")
	a.accept(waiting)
	f.clock.Advance(beat) // runner b never came back
	f.until("requeued", func() bool { return f.task(onB).State == events.TaskStateQueued })
	f.wantStates(onA, "queued", "leased", "running", "done")
	if got := f.task(onA); got.Summary != "survived" {
		t.Errorf("summary is %q", got.Summary)
	}
}

func TestCancel(t *testing.T) {
	ctx := context.Background()
	f := start(t, hub.Limits{Global: 1})
	m := f.connected("a", 2)
	running, waiting := f.create(spec("acme", "web")), f.create(spec("acme", "web"))
	lease := m.accept(running).LeaseID

	f.ok(f.hub.CancelTask(ctx, waiting))
	f.untilState(waiting, events.TaskStateCancelled, "")
	if err := f.hub.CancelTask(ctx, waiting); !errors.Is(err, store.ErrFinished) {
		t.Errorf("second cancel: %v", err)
	}
	if err := f.hub.CancelTask(ctx, string(newID())); !errors.Is(err, store.ErrNoTask) {
		t.Errorf("cancel of an unknown task: %v", err)
	}

	f.ok(f.hub.CancelTask(ctx, running))
	expect[runner.TaskCancel](m)
	// The slot stays taken until the runner has stopped. It is told again, in
	// case the connection broke.
	next := f.create(spec("acme", "web"))
	f.untilState(next, events.TaskStateQueued, "global slot full")
	m.send(runner.Heartbeat{Leases: []events.Ulid{lease}})
	expect[runner.TaskCancel](m)
	m.send(runner.LeaseAccept{LeaseID: lease})
	expect[runner.TaskCancel](m)
	m.send(runner.TaskDone{LeaseID: lease, Status: runner.TaskDoneStatusCancelled, Artifacts: []string{}})
	expect[runner.TaskAck](m)
	f.untilState(running, events.TaskStateCancelled, "")

	// A cancelled task of a dead runner ends with its lease and does not run again.
	m.accept(next)
	f.ok(f.hub.CancelTask(ctx, next))
	expect[runner.TaskCancel](m)
	f.clock.Advance(ttl)
	f.untilState(next, events.TaskStateCancelled, "lease 1 of 3 lost")

	m.connect()
	offered := f.create(spec("acme", "web"))
	offer := expect[runner.LeaseOffer](m)
	f.ok(f.hub.CancelTask(ctx, offered))
	expect[runner.TaskCancel](m)
	m.send(runner.LeaseReject{LeaseID: offer.LeaseID, Reason: "no free slot"})
	f.untilState(offered, events.TaskStateCancelled, "")
}

func TestHubRefusesBrokenEvents(t *testing.T) {
	hubs := func(typ events.EventType, data string) func(string) events.Event {
		return func(task string) events.Event {
			e := delta(task, 1, "")
			e.Type, e.Data = typ, json.RawMessage(data)
			return e
		}
	}
	for name, tc := range map[string]struct {
		event func(task string) events.Event
		text  string
	}{
		"a gap":            {func(task string) events.Event { return delta(task, 2, "") }, "seq 2, want 1"},
		"another stream":   {func(string) events.Event { return delta(string(newID()), 1, "") }, "is not the task's"},
		"the Hub's stream": {func(task string) events.Event { e := delta(task, 2, ""); e.Stream = "task-state/" + task; return e }, "is not the task's"},
		"a task state":     {hubs(events.EventTypeTaskState, `{"state":"done"}`), "may not write task.state"},
		"a plugin state":   {hubs(events.EventTypePluginState, `{"pluginId":"slack","version":"1.2.0","state":"crashed"}`), "may not write plugin.state"},
		"an approval":      {hubs(events.EventTypeApprovalResolved, `{"approvalId":"01JF8Z5Y0Q4M3V7K2N6P9R1T3Y","decision":"approve","by":"user"}`), "may not write approval.resolved"},
		"a project change": {hubs(events.EventTypeProjectChanged, `{"projectId":"web","version":1,"author":"user","reason":"approved","diff":""}`), "may not write project.changed"},
	} {
		t.Run(name, func(t *testing.T) {
			f := start(t, hub.Limits{})
			m := f.connected("a", 1)
			task := f.create(spec("acme", "web"))
			lease := m.accept(task).LeaseID
			m.send(runner.TaskEvent{LeaseID: lease, Event: tc.event(task)})
			m.expectClosed(tc.text)
			if entries, err := f.db.EventsAfter(context.Background(), 0, []string{"task/" + task}, 10); err != nil || len(entries) > 0 {
				t.Errorf("stored %v, %v", entries, err)
			}
			f.wantStates(task, "queued", "leased", "running")
		})
	}
}

func TestToolCallsHaveNoToolsYet(t *testing.T) {
	f := start(t, hub.Limits{})
	m := f.connected("a", 1)
	lease := m.accept(f.create(spec("acme", "web"))).LeaseID
	m.send(runner.ToolCall{LeaseID: lease, CallID: "c1", Name: "send_message", Args: runner.ToolCallArgs{}})
	if got := expect[runner.ToolResult](m); got.CallID != "c1" || !got.IsError {
		t.Errorf("got %+v", got)
	}
	m.send(runner.HookResult{LeaseID: lease, Hook: "test", Verdict: runner.HookResultVerdictPass})
	m.expectClosed("does not take *runner.HookResult")
}

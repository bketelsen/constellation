package hub_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/wire"
)

// step makes the delivery wait for a new task of a kind in a coding round.
func (f *fixture) step(d store.Delivery, kind runner.StepKind, round int) (store.Delivery, string) {
	f.t.Helper()
	s := spec("acme", "web")
	d.State, d.WaitsFor, d.Round, d.Reason = events.DeliveryStateStateCoding, events.DeliveryStateWaitsForTask, round, "waits for a task"
	d.Until, d.Resume = f.clock.Now().Add(time.Hour), ""
	d, err := f.db.SaveDelivery(context.Background(), store.DeliveryChange{Delivery: d,
		Task: &store.DeliveryTask{Task: newTask(s), Step: runner.Step{DeliveryID: events.Ulid(d.ID), Kind: kind, Base: d.Base, Branch: "constellation/x"}}})
	f.ok(err)
	f.hub.Wake()
	return d, d.TaskID
}

// report is what a runner says to the Hub on the stream of its task: a turn.started or a turn.finished
// with the tokens of the turn, in the order given.
func (f *fixture) report(m *machine, offer runner.LeaseOffer, turns ...int) {
	f.t.Helper()
	seq := offer.LastSeq
	var evs []events.Event
	add := func(typ events.EventType, data any) {
		raw, err := json.Marshal(data)
		f.ok(err)
		seq++
		evs = append(evs, events.Event{ID: newID(), Seq: seq, Stream: "task/" + string(offer.TaskID), TS: f.clock.Now().UTC(), Type: typ, Data: raw})
	}
	for _, n := range turns {
		if n < 0 { // a turn that starts only
			add(events.EventTypeTurnStarted, events.TurnStarted{AgentID: "coder", TaskID: offer.TaskID})
			continue
		}
		add(events.EventTypeTurnStarted, events.TurnStarted{AgentID: "coder", TaskID: offer.TaskID})
		add(events.EventTypeTurnFinished, events.TurnFinished{DurationMs: 10, Usage: events.Usage{Input: n, Output: 2 * n, CacheRead: 3 * n, CacheWrite: 4 * n, TotalTokens: 10 * n}})
	}
	f.ok(f.db.AppendTaskEvents(context.Background(), m.id, string(offer.LeaseID), evs))
}

func (f *fixture) delivered(client, id string) api.Delivery {
	f.t.Helper()
	status, answer := f.request("GET", "/v1/deliveries/"+id, client, "")
	if status != http.StatusOK {
		f.t.Fatalf("status %d: %s", status, answer)
	}
	var whole api.Delivery
	f.ok(wire.API.Decode([]byte(answer), &whole))
	return whole
}

func TestDeliveryHasItsTasks(t *testing.T) {
	f := start(t, hub.Limits{})
	client := f.client("laptop")
	m := f.connected("a", 1) // so the last task stays queued while the one before it runs
	d := f.admit("Title", "why")

	if got := f.delivered(client, d.ID); got.Tasks == nil || len(got.Tasks) != 0 {
		t.Errorf("a delivery without a task has %#v", got.Tasks)
	}
	if _, answer := f.request("GET", "/v1/deliveries/"+d.ID, client, ""); !strings.Contains(answer, `"tasks":[]`) {
		t.Errorf("the answer has no empty list: %s", answer)
	}

	// Round 1: a coder with two turns. Round 2: a coder that was tried again after a lost lease.
	d, first := f.step(d, runner.StepKindCode, 1)
	f.clock.Advance(2 * time.Second)
	offer := m.accept(first)
	f.report(m, offer, 1, 2)
	f.clock.Advance(2 * time.Second)
	m.end(offer.LeaseID, runner.TaskDoneStatusFailed, "stopped")

	f.clock.Advance(2 * time.Second)
	d, second := f.step(d, runner.StepKindCode, 2)
	offer = m.accept(second)
	f.report(m, offer, 4)
	f.clock.Advance(ttl) // the runner is silent: the attempt is lost
	m.expectClosed("")
	m.connect()
	offer = m.accept(second)
	f.report(m, offer, 5)
	f.clock.Advance(2 * time.Second)
	m.end(offer.LeaseID, runner.TaskDoneStatusFailed, "stopped")

	// Round 3: a task that runs and has not finished its turn, and one that nothing has reported.
	f.clock.Advance(2 * time.Second)
	d, third := f.step(d, runner.StepKindReview, 3)
	offer = m.accept(third)
	f.report(m, offer, 7, -1)
	running := f.delivered(client, d.ID).Tasks
	if len(running) != 3 {
		t.Fatalf("%d tasks: %+v", len(running), running)
	}
	c := running[2]
	if c.Step != runner.StepKindReview || c.Round != 3 || c.State != events.TaskStateRunning || c.EndedAt != nil || c.StartedAt == nil || c.TokensComplete || c.Tokens.Total != 70 {
		t.Errorf("running: %+v", c)
	}
	d, fourth := f.step(d, runner.StepKindAccept, 3)

	got := f.delivered(client, d.ID).Tasks
	if len(got) != 4 {
		t.Fatalf("%d tasks: %+v", len(got), got)
	}
	for i, id := range []string{first, second, third, fourth} {
		if string(got[i].ID) != id {
			t.Errorf("task %d is %s, want %s", i, got[i].ID, id)
		}
	}
	a, b, c, e := got[0], got[1], got[2], got[3]
	if a.Step != runner.StepKindCode || a.Round != 1 || a.State != events.TaskStateFailed {
		t.Errorf("first: %+v", a)
	}
	if a.StartedAt == nil || a.EndedAt == nil || !a.StartedAt.After(a.CreatedAt) || !a.EndedAt.After(*a.StartedAt) {
		t.Errorf("first times: %+v", a)
	}
	if want := (api.TaskTokens{Input: 3, Output: 6, CacheRead: 9, CacheWrite: 12, Total: 30}); a.Tokens != want || !a.TokensComplete {
		t.Errorf("first tokens: %+v complete %v", a.Tokens, a.TokensComplete)
	}
	if a.LastEvent == nil {
		t.Error("first has no last event")
	}
	// Both attempts count, and one of them ended without a report.
	if want := (api.TaskTokens{Input: 9, Output: 18, CacheRead: 27, CacheWrite: 36, Total: 90}); b.Round != 2 || b.Tokens != want || b.TokensComplete {
		t.Errorf("second: %+v", b)
	}
	// The delivery went on and the runner has been told to stop the one that runs, which has not ended.
	if c.State != events.TaskStateRunning || c.EndedAt != nil || c.TokensComplete || c.Tokens.Total != 70 {
		t.Errorf("being cancelled: %+v", c)
	}
	if e.Step != runner.StepKindAccept || e.State != events.TaskStateQueued || e.StartedAt != nil || e.EndedAt != nil || e.TokensComplete || e.Tokens != (api.TaskTokens{}) || e.LastEvent != nil {
		t.Errorf("without a report: %+v", e)
	}
}

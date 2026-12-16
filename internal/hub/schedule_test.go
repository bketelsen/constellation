package hub_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
)

func provider(name string) func(*runner.TaskSpec) {
	return func(s *runner.TaskSpec) {
		model := "m"
		s.Model = sidecar.Model{Kind: sidecar.ModelKindPi, Provider: &name, ID: &model}
	}
}

func projectSlots(n int) func(*runner.TaskSpec) {
	return func(s *runner.TaskSpec) { s.Project.Limits = &project.Limits{Slots: &n} }
}

func TestGlobalLimitQueuesTheSecondTask(t *testing.T) {
	f := start(t, hub.Limits{Global: 1})
	m := f.connected("a", 4)
	first, second := f.create(spec("acme", "web")), f.create(spec("other", "api"))
	lease := m.accept(first).LeaseID
	f.untilState(second, events.TaskStateQueued, "global slot full")
	m.quiet()

	m.finish(lease, "Fixed.")
	m.finish(m.accept(second).LeaseID, "Fixed too.")
	f.wantStates(first, "queued", "leased", "running", "done")
	f.wantStates(second, "queued", "queued (global slot full)", "leased", "running", "done")
	if got := f.task(first); got.Summary != "Fixed." || !got.LeaseUntil.IsZero() {
		t.Errorf("finished task is %+v", got)
	}
}

// Each level blocks the second task while every other level has room, and a
// third task that does not share the full level runs past it.
func TestEachSlotLevel(t *testing.T) {
	for _, tc := range []struct {
		name          string
		limits        hub.Limits
		first, second runner.TaskSpec
		third         *runner.TaskSpec
		reason        string
	}{
		{"owner", hub.Limits{Owner: 1}, spec("acme", "web"), spec("acme", "api"), new(spec("other", "site")), "owner slot full"},
		{"one owner's own limit", hub.Limits{Owner: 5, Owners: map[string]int{"acme": 1}}, spec("acme", "web"), spec("acme", "api"), new(spec("other", "site")), "owner slot full"},
		{"project", hub.Limits{Project: 1}, spec("acme", "web"), spec("acme", "web"), new(spec("other", "site")), "project slot full"},
		{"project's own limit", hub.Limits{Project: 5}, spec("acme", "web", projectSlots(1)), spec("acme", "web", projectSlots(1)), new(spec("acme", "api")), "project slot full"},
		{"provider", hub.Limits{Providers: map[string]int{"p": 1}}, spec("acme", "web", provider("p")), spec("other", "api", provider("p")), new(spec("acme", "web", provider("q"))), "provider rate limit reached"},
		{"runner", hub.Limits{}, spec("acme", "web"), spec("other", "api"), nil, "runner slot full"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := start(t, tc.limits)
			slots := 4
			if tc.third == nil {
				slots = 1
			}
			m := f.connected("a", slots)
			first, second := f.create(tc.first), f.create(tc.second)
			lease := m.accept(first).LeaseID
			f.untilState(second, events.TaskStateQueued, tc.reason)
			held := []events.Ulid{lease}
			if tc.third != nil {
				held = append(held, m.accept(f.create(*tc.third)).LeaseID)
			}
			if tc.name == "provider" {
				// The end of a task does not help: the limit counts starts per minute.
				m.finish(lease, "")
				m.quiet()
				f.pass(55*time.Second, map[*machine][]events.Ulid{m: held[1:]})
				f.untilState(second, events.TaskStateQueued, tc.reason)
				f.clock.Advance(beat)
			} else {
				m.quiet()
				m.finish(lease, "")
			}
			m.accept(second)
		})
	}
}

// With every level limited, a task starts only when all of them have room. The
// reason names the first full one, in the order of the levels.
func TestStackedSlotLevels(t *testing.T) {
	f := start(t, hub.Limits{Global: 5, Owner: 4, Project: 3, Providers: map[string]int{"p": 2}})
	m := f.connected("a", 1)
	web := spec("acme", "web", provider("p"))
	leases := map[string]events.Ulid{}
	task := f.create(web)
	leases[task] = m.accept(task).LeaseID

	// Each step opens the level that blocked the last one.
	waiting := f.create(web)
	f.untilState(waiting, events.TaskStateQueued, "runner slot full")
	n := f.connected("b", 10)
	leases[waiting] = n.accept(waiting).LeaseID
	waiting = f.create(web)
	for _, step := range []struct {
		limits hub.Limits
		reason string
	}{
		{hub.Limits{Global: 2, Owner: 2, Project: 2, Providers: map[string]int{"p": 2}}, "global slot full"},
		{hub.Limits{Global: 3, Owner: 2, Project: 2, Providers: map[string]int{"p": 2}}, "owner slot full"},
		{hub.Limits{Global: 3, Owner: 3, Project: 2, Providers: map[string]int{"p": 2}}, "project slot full"},
		{hub.Limits{Global: 3, Owner: 3, Project: 3, Providers: map[string]int{"p": 2}}, "provider rate limit reached"},
	} {
		f.hub.SetLimits(step.limits)
		f.untilState(waiting, events.TaskStateQueued, step.reason)
		n.quiet()
	}
	f.hub.SetLimits(hub.Limits{Global: 3, Owner: 3, Project: 3, Providers: map[string]int{"p": 3}})
	n.accept(waiting)
	f.untilState(f.create(spec("other", "api")), events.TaskStateQueued, "global slot full")
}

// A task that meets the limit of its provider keeps the next ones away from it, until the
// limit is over. Other providers go on.
func TestALimitPausesItsProvider(t *testing.T) {
	f := start(t, hub.Limits{})
	m := f.connected("a", 4)
	lease := m.accept(f.create(spec("acme", "web", provider("p")))).LeaseID
	m.send(runner.TaskDone{LeaseID: lease, Status: runner.TaskDoneStatusFailed, Summary: "used up", Artifacts: []string{}, LimitedForMs: new(int((90 * time.Second).Milliseconds()))})
	expect[runner.TaskAck](m)
	until := f.clock.Now().Add(90 * time.Second)
	waiting := f.create(spec("acme", "web", provider("p")))
	f.untilState(waiting, events.TaskStateQueued, "the limit of p is reached, next try at "+until.UTC().Format("2006-01-02 15:04 UTC"))
	other := m.accept(f.create(spec("acme", "web", provider("q")))).LeaseID
	m.quiet()
	f.pass(90*time.Second-beat, map[*machine][]events.Ulid{m: {other}})
	m.quiet()
	f.clock.Advance(beat)
	m.accept(waiting)
}

func TestQueueOrder(t *testing.T) {
	f := start(t, hub.Limits{Global: 1})
	var ids []string
	for _, p := range []store.Priority{store.Scheduled, store.ChiefDelegated, store.UserStarted, store.ChiefDelegated, store.UserStarted} {
		ids = append(ids, f.queue(spec("acme", "web"), p))
	}
	f.untilState(ids[0], events.TaskStateQueued, "no runner connected")
	open, err := f.db.OpenTasks(context.Background())
	f.ok(err)
	want := []string{ids[2], ids[4], ids[1], ids[3], ids[0]}
	if !slices.EqualFunc(open, want, func(task store.Task, id string) bool { return task.ID == id }) {
		t.Errorf("OpenTasks = %v, want %v", open, want)
	}
	m := f.connected("a", 4)
	for _, id := range want {
		m.finish(m.accept(id).LeaseID, "")
	}
}

func TestTasksSpreadOverRunners(t *testing.T) {
	f := start(t, hub.Limits{})
	a, b := f.connected("a", 2), f.connected("b", 3)
	for _, m := range []*machine{b, a, b, a, b} { // most free slots, then by name
		m.accept(f.create(spec("acme", "web")))
	}
}

func TestMatchSeesTrustAndDecides(t *testing.T) {
	f := start(t, hub.Limits{}, func(cfg *hub.Config) {
		cfg.Match = func(s runner.TaskSpec, r hub.Runner) hub.Refusal {
			if !slices.Contains(r.Trust.Owners, string(s.Project.Owner)) {
				return hub.Refusal{Reason: fmt.Sprintf("%s may not run tasks of %s", r.Name, s.Project.Owner)}
			}
			return hub.Refusal{}
		}
	})
	task := f.create(spec("acme", "web"))
	a := f.register("a", 5, store.Trust{Owners: []string{"other"}})
	a.connect()
	f.untilState(task, events.TaskStateQueued, "a may not run tasks of acme")
	b := f.register("b", 5, store.Trust{Owners: []string{"acme"}, MaxSlots: 1})
	if got := b.connect(); got.Slots != 1 || got.HeartbeatMs != 5000 {
		t.Errorf("welcome with %+v", got)
	}
	b.accept(task)
	f.untilState(f.create(spec("acme", "web")), events.TaskStateQueued, "runner slot full")
	a.quiet()
}

func TestRejectedOfferWaitsBeforeTheSameRunnerGetsItAgain(t *testing.T) {
	f := start(t, hub.Limits{Providers: map[string]int{"p": 1}})
	m := f.connected("a", 4)
	task := f.create(spec("acme", "web", provider("p")))
	offer := expect[runner.LeaseOffer](m)
	m.send(runner.LeaseReject{LeaseID: offer.LeaseID, Reason: "no free slot"})
	f.untilState(task, events.TaskStateQueued, "runner rejected it: no free slot")
	m.quiet()
	if got := f.task(task); got.Attempts != 0 {
		t.Errorf("a rejected offer counts as %d attempts", got.Attempts)
	}
	m.send(runner.TaskDone{LeaseID: offer.LeaseID, Status: runner.TaskDoneStatusDone, Artifacts: []string{}})
	expect[runner.LeaseLost](m)

	f.pass(ttl-beat, map[*machine][]events.Ulid{m: nil})
	f.clock.Advance(beat)
	if again := m.accept(task); again.Attempt != 1 || again.LeaseID == offer.LeaseID {
		t.Errorf("second offer is %+v", again)
	}
	f.wantStates(task, "queued", "leased", "queued (runner rejected it: no free slot)", "leased", "running")
}

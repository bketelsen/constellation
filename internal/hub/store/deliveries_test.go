package store_test

import (
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
)

// admitted returns a store with one project and one delivery in it.
func admitted(t *testing.T) (s *store.Store, path string, d store.Delivery) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "hub.db")
	s = open(t, path)
	if _, _, err := s.ApplyProject(ctx, project.ProjectSpec{Project: "web", Owner: "acme", Repo: "https://github.com/acme/web.git"}, "test", "test"); err != nil {
		t.Fatal(err)
	}
	d, created, err := s.Admit(ctx, store.Approval{Key: "1", By: "me", Project: "web", Repo: "acme/web", Issue: 7, Title: "Slow", Body: "Fast."}, later)
	if err != nil || !created {
		t.Fatalf("created %t, %v", created, err)
	}
	return s, path, d
}

var later = time.Date(2026, 12, 15, 13, 0, 0, 0, time.UTC)

func step(d store.Delivery) *store.DeliveryTask {
	return &store.DeliveryTask{Task: api.NewTask{AgentID: "coder", Model: sidecar.Model{Kind: sidecar.ModelKindScripted, Script: []sidecar.ModelScriptElem{{}}}, Project: "web", Prompt: "Go."},
		Step: runner.Step{DeliveryID: events.Ulid(d.ID), Kind: runner.StepKindCode, Base: "main", Branch: "b"}}
}

// An open delivery waits for exactly one of a task with a limit, an event with a
// limit, or the owner. The database refuses everything else, whoever writes it.
func TestOpenDeliveryHasOneNextStep(t *testing.T) {
	s, path, d := admitted(t)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // the test is over
	task, err := s.CreateTask(ctx, step(d).Task, store.UserStarted)
	if err != nil {
		t.Fatal(err)
	}
	states := []string{"admitted", "planning", "coding", "checking", "verifying", "ready", "needs_owner", "merged", "closed", "cancelled"}
	allowed := map[string][]string{ // what it waits for, with which of task and limit
		"task task until": {"planning", "coding", "verifying"},
		"event until":     {"admitted", "checking", "verifying"},
		"owner":           {"ready", "needs_owner"},
		"nothing":         {"merged", "closed", "cancelled"},
	}
	stored := 0
	for _, state := range states {
		for _, waits := range []string{"task", "event", "owner", "nothing", "", "else"} {
			for _, with := range []string{"", " task", " until", " task until"} {
				for _, reason := range []string{"", "why"} {
					var taskID, until any
					if strings.Contains(with, "task") {
						taskID = task.ID
					}
					if strings.Contains(with, "until") {
						until = later.UnixMilli()
					}
					resume := ""
					if state == "ready" || state == "needs_owner" {
						resume = "coding"
					}
					_, err := db.ExecContext(ctx, "UPDATE deliveries SET state = ?, waits_for = ?, task_id = ?, until = ?, reason = ?, resume = ?", state, waits, taskID, until, reason, resume)
					want := slices.Contains(allowed[waits+with], state) && (reason != "" || waits == "nothing")
					if (err == nil) != want {
						t.Errorf("%s, waits for %q with%q, reason %q: stored %t, want %t (%v)", state, waits, with, reason, err == nil, want, err)
					}
					if err == nil {
						stored++
					}
				}
			}
		}
	}
	if stored != 14 {
		t.Errorf("%d forms can be stored, want 14", stored)
	}
	for _, change := range []string{"UPDATE deliveries SET waits_for = NULL", "UPDATE deliveries SET issue_body = 'x'", "UPDATE deliveries SET approved_by = 'x'", "DELETE FROM deliveries",
		"UPDATE deliveries SET state = 'ready', waits_for = 'owner', task_id = NULL, until = NULL, reason = 'why', resume = ''"} {
		if _, err := db.ExecContext(ctx, change); err == nil {
			t.Errorf("%s: is allowed", change)
		}
	}
}

func TestSaveDelivery(t *testing.T) {
	s, _, d := admitted(t)
	d.State, d.WaitsFor, d.Reason = events.DeliveryStateStateCoding, events.DeliveryStateWaitsForTask, "the coder"
	first, err := s.SaveDelivery(ctx, store.DeliveryChange{Delivery: d, Task: step(d), Results: []store.DeliveryResult{{Kind: "plan", Pass: true, Model: "m"}}})
	if err != nil {
		t.Fatal(err)
	}
	if task, err := s.Task(ctx, first.TaskID); err != nil || task.Spec.Step == nil || string(task.Spec.Step.DeliveryID) != d.ID || !first.Until.Equal(later) {
		t.Errorf("task %+v, %v", task, err)
	}

	// Who read an older form changes nothing: no task, no evidence, no event.
	before := count(t, s)
	if _, err := s.SaveDelivery(ctx, store.DeliveryChange{Delivery: d, Task: step(d), Results: []store.DeliveryResult{{Kind: "ci", Head: "x"}}}); !errors.Is(err, store.ErrStale) {
		t.Errorf("a stale change: %v", err)
	}
	// Nor does a change of which one part is refused.
	headless, untitled := first, first
	headless.Head = "not a commit"
	untitled.Findings = runner.Findings{{Title: "", Detail: "no title"}}
	for _, bad := range []store.Delivery{headless, untitled} {
		if _, err := s.SaveDelivery(ctx, store.DeliveryChange{Delivery: bad, Task: step(d), Results: []store.DeliveryResult{{Kind: "ci", Head: "x"}}}); err == nil {
			t.Error("what does not fit the schema is stored")
		}
	}
	if got := count(t, s); got != before {
		t.Errorf("a refused change wrote something: %v, before %v", got, before)
	}

	// The second task replaces the first, which must not go on.
	second, err := s.SaveDelivery(ctx, store.DeliveryChange{Delivery: first, Task: step(d)})
	if err != nil {
		t.Fatal(err)
	}
	if old, err := s.Task(ctx, first.TaskID); err != nil || old.State != events.TaskStateCancelled || second.TaskID == first.TaskID {
		t.Errorf("the first task is %s, %v", old.State, err)
	}
	for i := range 130 {
		second.Findings = append(second.Findings, runner.Finding{Title: "f", Detail: "d", Line: new(i + 1)})
	}
	if third, err := s.SaveDelivery(ctx, store.DeliveryChange{Delivery: second}); err != nil || len(third.Findings) != 130 || third.TaskID != second.TaskID {
		t.Errorf("%d findings, task %s, %v", len(third.Findings), third.TaskID, err)
	}
}

func count(t *testing.T, s *store.Store) (out [3]int) {
	t.Helper()
	entries, err := s.EventsAfter(ctx, 0, nil, 1000)
	if err != nil {
		t.Fatal(err)
	}
	tasks, err := s.OpenTasks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	open, err := s.OpenDeliveries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	results, err := s.DeliveryResults(ctx, open[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	return [3]int{len(entries), len(tasks), len(results)}
}

// A cancelled delivery is open again at the end of the order, and not while the issue has another open one.
func TestReopenDelivery(t *testing.T) {
	s, _, d := admitted(t)
	reopened := func(d store.Delivery) store.DeliveryChange {
		d.State, d.WaitsFor, d.Reason, d.Until = events.DeliveryStateStateCoding, events.DeliveryStateWaitsForTask, "the coder", later
		return store.DeliveryChange{Delivery: d, Task: step(d), Reopen: true}
	}
	// An open delivery is not reopened, and nothing is written.
	before := count(t, s)
	if _, err := s.SaveDelivery(ctx, reopened(d)); !errors.Is(err, store.ErrStale) {
		t.Fatalf("an open delivery: %v", err)
	}
	if got := count(t, s); got != before {
		t.Errorf("a refused change wrote %v, before %v", got, before)
	}
	d.State, d.WaitsFor, d.Reason, d.Until = events.DeliveryStateStateCancelled, events.DeliveryStateWaitsForNothing, "", time.Time{}
	d, err := s.SaveDelivery(ctx, store.DeliveryChange{Delivery: d})
	if err != nil {
		t.Fatal(err)
	}
	other, created, err := s.Admit(ctx, store.Approval{Key: "2", By: "me", Project: "web", Repo: "acme/web", Issue: 8, Title: "Slow", Body: "Fast."}, later)
	if err != nil || !created {
		t.Fatalf("%t, %v", created, err)
	}
	// The issue has another open delivery.
	again, _, err := s.Admit(ctx, store.Approval{Key: "3", By: "me", Project: "web", Repo: "acme/web", Issue: 7, Title: "Slow", Body: "Fast."}, later)
	if err != nil || again.ID == d.ID {
		t.Fatalf("%+v, %v", again, err)
	}
	before1 := countEvents(t, s)
	if _, err := s.SaveDelivery(ctx, reopened(d)); !errors.Is(err, store.ErrOtherOpen) {
		t.Fatalf("another open delivery: %v", err)
	}
	if got := countEvents(t, s); got != before1 || stateOf(t, s, d.ID) != events.DeliveryStateStateCancelled {
		t.Errorf("a refused reopen left %d events, was %d", got, before1)
	}
	// The other one ends, and then the first one goes to the end of the order, with an event.
	again.State, again.WaitsFor, again.Reason, again.Until = events.DeliveryStateStateCancelled, events.DeliveryStateWaitsForNothing, "", time.Time{}
	if _, err := s.SaveDelivery(ctx, store.DeliveryChange{Delivery: again}); err != nil {
		t.Fatal(err)
	}
	now, err := s.SaveDelivery(ctx, reopened(d))
	if err != nil || now.State != events.DeliveryStateStateCoding || now.TaskID == "" {
		t.Fatalf("%+v, %v", now, err)
	}
	if got := countEvents(t, s); got <= before1 {
		t.Error("the reopen has no event")
	}
	ids, err := s.DeliveriesToMove(ctx)
	if err != nil || !slices.Equal(ids, []string{other.ID, d.ID}) {
		t.Errorf("order %v, %v", ids, err)
	}
}

func countEvents(t *testing.T, s *store.Store) int {
	t.Helper()
	entries, err := s.EventsAfter(ctx, 0, nil, 1000)
	if err != nil {
		t.Fatal(err)
	}
	return len(entries)
}

func stateOf(t *testing.T, s *store.Store, id string) events.DeliveryStateState {
	t.Helper()
	d, err := s.Delivery(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return d.State
}

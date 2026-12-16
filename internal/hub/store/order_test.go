package store_test

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
)

// The steps of deliveries run in the order of the deliveries. All other tasks keep the place that
// their age gives them, and the scheduler, the snapshot and the list of tasks agree.
func TestTheOrderOfTheQueue(t *testing.T) {
	now := clock.NewFake(time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC))
	s := openAt(t, filepath.Join(t.TempDir(), "hub.db"), now)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	_, _, err := s.ApplyProject(ctx, project.ProjectSpec{Project: "web", Owner: "acme", Repo: "https://github.com/acme/web.git"}, "test", "")
	check(err)
	names := map[string]string{} // of the tasks
	task := func(name string) api.NewTask {
		return api.NewTask{Project: "web", AgentID: name, Prompt: "go", Model: sidecar.Model{Kind: sidecar.ModelKindClaude, ID: new("opus")}}
	}
	alone := func(name string, p store.Priority) {
		made, err := s.CreateTask(ctx, task(name), p)
		check(err)
		names[made.ID] = name
	}
	admit := func(issue int) store.Delivery {
		d, _, err := s.Admit(ctx, store.Approval{Key: fmt.Sprint(issue), By: "me", Project: "web", Repo: "acme/web", Issue: issue, Title: "T"}, now.Now().Add(time.Hour))
		check(err)
		return d
	}
	step := func(d store.Delivery, name string) store.Delivery {
		d.State, d.WaitsFor, d.Reason = events.DeliveryStateStateCoding, events.DeliveryStateWaitsForTask, "the coder"
		d, err := s.SaveDelivery(ctx, store.DeliveryChange{Delivery: d, Task: &store.DeliveryTask{Task: task(name),
			Step: runner.Step{DeliveryID: events.Ulid(d.ID), Kind: runner.StepKindCode, Base: "main", Branch: "b"}}})
		check(err)
		names[d.TaskID] = name
		return d
	}
	first, second, third := admit(1), admit(2), admit(3)
	alone("later", store.UserStarted+1)
	alone("a", store.UserStarted)
	third = step(third, "three")
	alone("b", store.UserStarted)
	first = step(first, "one")
	second = step(second, "two")
	alone("c", store.UserStarted)

	order := func(want string) {
		t.Helper()
		board, err := s.Board(ctx)
		check(err)
		open, err := s.OpenTasks(ctx)
		check(err)
		snap, err := s.Snapshot(ctx)
		check(err)
		var lists [3][]string
		for _, w := range board.Waiting {
			lists[0] = append(lists[0], names[w.ID])
		}
		for _, o := range open {
			lists[1] = append(lists[1], names[o.ID])
		}
		for _, o := range snap.Tasks {
			lists[2] = append(lists[2], names[string(o.ID)])
		}
		for i, got := range lists {
			if strings.Join(got, " ") != want {
				t.Errorf("list %d is %q, want %q", i, got, want)
			}
		}
	}
	order("a one b two three c later")

	move := store.Change{ID: "01KCKZSR00ZZZZZZZZZZZZZZZZ", Request: "first three"}
	check(s.MoveFirst(ctx, third.ID, move))
	order("a three b one two c later")
	check(s.MoveFirst(ctx, second.ID, store.Change{}))
	order("a two b three one c later")
	// The same change again moves nothing, and its id stands for nothing else.
	check(s.MoveFirst(ctx, third.ID, move))
	order("a two b three one c later")
	if err := s.MoveFirst(ctx, first.ID, store.Change{ID: move.ID, Request: "first one"}); !errors.Is(err, store.ErrOtherChange) {
		t.Errorf("another change with the same id: %v", err)
	}
	// A new delivery comes last.
	step(admit(4), "four")
	order("a two b three one c four later")

	list, err := s.DeliverySummaries(ctx, 5)
	check(err)
	var issues []int
	for _, d := range list {
		issues = append(issues, d.Issue)
	}
	if !slices.Equal(issues, []int{2, 3, 1, 4}) {
		t.Errorf("the deliveries are %v", issues)
	}

	// What has ended has no place.
	second, err = s.Delivery(ctx, second.ID)
	check(err)
	second.State, second.WaitsFor, second.Until, second.Reason, second.TaskID = events.DeliveryStateStateMerged, events.DeliveryStateWaitsForNothing, time.Time{}, "", ""
	_, err = s.SaveDelivery(ctx, store.DeliveryChange{Delivery: second})
	check(err)
	if err := s.MoveFirst(ctx, second.ID, store.Change{}); !errors.Is(err, store.ErrStale) {
		t.Errorf("a delivery that has ended: %v", err)
	}
	order("a three b one c four later")
}

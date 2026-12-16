package store_test

import (
	"errors"
	"path/filepath"
	"slices"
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

// What waits for the owner comes first, then what is open, then the newest end.
func TestDeliverySummaries(t *testing.T) {
	now := clock.NewFake(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	s := openAt(t, filepath.Join(t.TempDir(), "hub.db"), now)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	_, _, err := s.ApplyProject(ctx, project.ProjectSpec{Project: "web", Owner: "acme", Repo: "https://github.com/acme/web.git"}, "test", "")
	check(err)
	var all []store.Delivery
	for i := range 7 {
		d, _, err := s.Admit(ctx, store.Approval{Key: string(rune('a' + i)), By: "me", Project: "web", Repo: "acme/web", Issue: i + 1, Title: "T", Level: "L2"}, now.Now().Add(time.Hour))
		check(err)
		all = append(all, d)
	}
	end := func(i int) {
		d := all[i]
		d.State, d.WaitsFor, d.Until, d.Reason = events.DeliveryStateStateMerged, events.DeliveryStateWaitsForNothing, time.Time{}, ""
		now.Advance(time.Second)
		_, err := s.SaveDelivery(ctx, store.DeliveryChange{Delivery: d})
		check(err)
	}
	end(1)
	end(6)
	end(0)
	stopped := all[5]
	stopped.State, stopped.WaitsFor, stopped.Until, stopped.Reason, stopped.Resume = events.DeliveryStateStateNeedsOwner, events.DeliveryStateWaitsForOwner, time.Time{}, "why", events.DeliveryStateStateCoding
	_, err = s.SaveDelivery(ctx, store.DeliveryChange{Delivery: stopped})
	check(err)
	coding := all[3]
	coding.State, coding.WaitsFor, coding.Reason, coding.Round = events.DeliveryStateStateCoding, events.DeliveryStateWaitsForTask, "the coder", 2
	now.Advance(time.Second)
	coding, err = s.SaveDelivery(ctx, store.DeliveryChange{Delivery: coding, Task: &store.DeliveryTask{
		Task: api.NewTask{Project: "web", AgentID: "coder", Prompt: "go", Model: sidecar.Model{Kind: sidecar.ModelKindClaude, ID: new("opus")}},
		Step: runner.Step{DeliveryID: events.Ulid(coding.ID), Kind: runner.StepKindCode, Base: "main", Branch: "b"}}})
	check(err)

	list, err := s.DeliverySummaries(ctx, 2)
	check(err)
	var issues []int
	for _, d := range list {
		issues = append(issues, d.Issue)
	}
	if want := []int{6, 3, 4, 5, 1, 7}; !slices.Equal(issues, want) {
		t.Errorf("the order is %v, want %v", issues, want)
	}
	if d := list[0]; *d.Status.Reason != "why" || d.Task != nil || *d.Status.Level != "L2" {
		t.Errorf("%+v", d)
	}
	d := list[2]
	if d.Task == nil || string(d.Task.ID) != coding.TaskID || d.Task.State != events.TaskStateQueued || d.Task.Reason != nil || d.Task.Model != "claude/opus" ||
		d.Status.Round != 2 || !d.UpdatedAt.Equal(now.Now()) || !d.CreatedAt.Equal(coding.CreatedAt) || d.Project != "web" || d.Repo != "acme/web" {
		t.Errorf("%+v, %+v", d, d.Task)
	}
	if one, err := s.DeliverySummary(ctx, coding.ID); err != nil || one.ID != d.ID || one.Task == nil {
		t.Errorf("%+v, %v", one, err)
	}
	if _, err := s.DeliverySummary(ctx, "x"); !errors.Is(err, store.ErrNoDelivery) {
		t.Error(err)
	}
}

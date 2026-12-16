package store_test

import (
	"database/sql"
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
	path := filepath.Join(t.TempDir(), "hub.db")
	s := openAt(t, path, now)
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

	// The label of the first that ended goes only now. That is no new end.
	late, err := s.Delivery(ctx, all[1].ID)
	check(err)
	late.Labelled = false
	_, err = s.SaveDelivery(ctx, store.DeliveryChange{Delivery: late})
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
	// One that the engine cannot read hides no other, and is there itself.
	raw, err := sql.Open("sqlite", path)
	check(err)
	defer raw.Close() //nolint:errcheck // the test is over
	_, err = raw.ExecContext(ctx, "UPDATE deliveries SET coders = 'x', findings = '[1]' WHERE issue = 4")
	check(err)
	if _, err := s.Delivery(ctx, coding.ID); err == nil {
		t.Error("the delivery can be read")
	}
	if list, err := s.DeliverySummaries(ctx, 2); err != nil || len(list) != 6 || list[2].Issue != 4 {
		t.Errorf("%+v, %v", list, err)
	}
	if one, err := s.DeliverySummary(ctx, coding.ID); err != nil || one.ID != d.ID || one.Task == nil {
		t.Errorf("%+v, %v", one, err)
	}
	if _, err := s.DeliverySummary(ctx, "x"); !errors.Is(err, store.ErrNoDelivery) {
		t.Error(err)
	}
}

// What is read of one delivery belongs together, also while it changes.
func TestWholeDeliveryIsFromOneMoment(t *testing.T) {
	s, _, d := admitted(t)
	const changes = 300
	ended := make(chan error, 1)
	go func() {
		now := d
		var err error
		for i := 1; i <= changes && err == nil; i++ {
			now.Round = i
			now, err = s.SaveDelivery(ctx, store.DeliveryChange{Delivery: now, Results: []store.DeliveryResult{{Kind: "ci", Head: "x"}}})
		}
		ended <- err
	}()
	for round := 0; round < changes; {
		summary, whole, results, _, err := s.WholeDelivery(ctx, d.ID)
		if err != nil {
			t.Fatal(err)
		}
		if round = whole.Round; summary.Status.Round != round || len(results) != round {
			t.Fatalf("round %d of the summary, %d of the delivery, %d results", summary.Status.Round, round, len(results))
		}
		select {
		case err := <-ended:
			if err != nil {
				t.Fatal(err)
			}
			return
		default:
		}
	}
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
}

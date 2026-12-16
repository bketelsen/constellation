package store_test

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/events"
)

// The task list and the cancel of a task need no spec: a spec that cannot be decoded does not
// stop them, and so a large one is not loaded or kept in the spec cache for them.
func TestTaskSummariesDoNotReadTheSpec(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.db")
	s := open(t, path)
	plain, err := create(s)
	if err != nil {
		t.Fatal(err)
	}
	step, err := s.CreateTask(ctx, newTask, store.UserStarted)
	if err != nil {
		t.Fatal(err)
	}
	junk, err := s.CreateTask(ctx, newTask, store.UserStarted)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close() //nolint:errcheck // the test is over
	for id, spec := range map[string]string{plain.ID: `{"agentId":""}`, step.ID: `{"agentId":"","step":{"kind":"code"}}`} {
		if _, err := raw.ExecContext(ctx, "UPDATE tasks SET spec = ? WHERE id = ?", spec, id); err != nil {
			t.Fatal(err)
		}
	}
	// SQLite cannot parse this one, so any read of the spec column in the list fails it.
	if _, err := raw.ExecContext(ctx, "UPDATE tasks SET spec = 'not json' WHERE id = ?", junk.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Task(ctx, plain.ID); !errors.Is(err, store.ErrUnreadable) {
		t.Fatalf("the corrupt spec reads as %v, the test needs it to be unreadable", err)
	}

	list, err := s.TaskSummaries(ctx)
	if err != nil || len(list) != 3 || string(list[0].ID) != plain.ID || string(list[1].ID) != step.ID || list[0].State != events.TaskStateQueued || list[0].Project != "web" {
		t.Fatalf("TaskSummaries = %+v, %v", list, err)
	}
	for id, want := range map[string]bool{plain.ID: false, step.ID: true} {
		if got, isStep, err := s.TaskSummary(ctx, id); err != nil || isStep != want || string(got.ID) != id {
			t.Errorf("TaskSummary(%s) = %+v, step %v, %v; want step %v", id, got, isStep, err, want)
		}
	}
	if _, _, err := s.TaskSummary(ctx, "nope"); !errors.Is(err, store.ErrNoTask) {
		t.Errorf("TaskSummary of an unknown task: %v", err)
	}
}

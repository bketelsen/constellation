package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
)

// manyTasks makes a delivery of tasks, each with a stream of eventsEach events.
func manyTasks(t *testing.T, tasks, eventsEach int) (*Store, string) {
	t.Helper()
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "hub.db"), clock.NewFake(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	_, _, err = s.ApplyProject(ctx, project.ProjectSpec{Project: "web", Owner: "acme", Repo: "https://github.com/acme/web.git"}, "test", "")
	check(err)
	d, _, err := s.Admit(ctx, Approval{Key: "k", By: "me", Project: "web", Repo: "acme/web", Issue: 1, Title: "T"}, s.clock.Now().Add(time.Hour))
	check(err)
	for round := 1; round <= tasks; round++ {
		d.State, d.WaitsFor, d.Round, d.Reason, d.Resume, d.Until = events.DeliveryStateStateCoding, events.DeliveryStateWaitsForTask, round, "waits", "", s.clock.Now().Add(time.Hour)
		d, err = s.SaveDelivery(ctx, DeliveryChange{Delivery: d, Task: &DeliveryTask{
			Task: api.NewTask{Project: "web", AgentID: "coder", Prompt: "Fix.", Model: sidecar.Model{Kind: sidecar.ModelKindScripted, Script: []sidecar.ModelScriptElem{{}}}},
			Step: runner.Step{DeliveryID: events.Ulid(d.ID), Kind: runner.StepKindCode, Base: "main", Branch: "b"}}})
		check(err)
		tx, err := s.write.BeginTx(ctx, nil)
		check(err)
		stmt, err := tx.PrepareContext(ctx, "INSERT INTO events (id, stream, seq, ts, type, data) VALUES (?, ?, ?, ?, ?, ?)")
		check(err)
		for seq := 1; seq <= eventsEach; seq++ {
			typ, data := "text.delta", `{"messageId":"m","delta":"x"}`
			switch {
			case seq%100 == 1:
				typ, data = "turn.started", `{"agentId":"coder","taskId":"`+d.TaskID+`"}`
			case seq%100 == 99:
				typ, data = "turn.finished", `{"usage":{"input":1,"output":2,"cacheRead":3,"cacheWrite":4,"totalTokens":10,"cost":0},"durationMs":1,"aborted":false}`
			}
			_, err := stmt.ExecContext(ctx, ulid.Make().String(), "task/"+d.TaskID, seq, "2026-12-15T12:00:00Z", typ, data)
			check(err)
		}
		check(stmt.Close())
		check(tx.Commit())
	}
	return s, d.ID
}

// The sums seek on the stream of a task: no query reads the whole log.
func TestDeliveryTasksPlan(t *testing.T) {
	ctx := context.Background()
	s, _ := manyTasks(t, 2, 300)
	for name, q := range map[string]string{"delivery": deliveryTaskEvents, "state": taskStateEvents, "tokens": taskTokens, "last": taskLastEvent} {
		rows, err := s.read.QueryContext(ctx, "EXPLAIN QUERY PLAN "+q, "x")
		if err != nil {
			t.Fatal(name, err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		_ = rows.Close()
		t.Logf("%s: %s", name, strings.Join(plan, " | "))
		for _, d := range plan {
			if strings.HasPrefix(d, "SCAN events") && !strings.Contains(d, "INDEX") || strings.Contains(d, "SCAN events USING INDEX") && !strings.Contains(d, "stream=") {
				t.Errorf("%s: %q reads the whole log", name, d)
			}
			if strings.HasPrefix(d, "SEARCH events") && !strings.Contains(d, "stream=?") {
				t.Errorf("%s: %q does not seek on the stream", name, d)
			}
		}
	}
}

// A delivery of ten tasks of some thousand events each has all sums. No wall clock here: the plan
// test shows that no query reads the whole log.
func TestDeliveryTasksMany(t *testing.T) {
	ctx := context.Background()
	s, id := manyTasks(t, 10, 5000)
	w, err := s.WholeDelivery(ctx, id)
	tasks := w.Tasks
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 10 || tasks[9].Tokens.Total != 500 || tasks[9].Tokens.Input != 50 {
		t.Fatalf("%d tasks, the last: %+v", len(tasks), tasks[len(tasks)-1])
	}
}

// Valid reports near the schema maximum do not sum to more than the schema allows.
func TestDeliveryTasksTokensClamped(t *testing.T) {
	ctx := context.Background()
	s, id := manyTasks(t, 1, 3)
	w, err := s.WholeDelivery(ctx, id)
	tasks := w.Tasks
	if err != nil || len(tasks) != 1 {
		t.Fatal(err, tasks)
	}
	big := `{"usage":{"input":9007199254740991,"output":9007199254740991,"cacheRead":9007199254740991,"cacheWrite":9007199254740991,"totalTokens":9007199254740991,"cost":0},"durationMs":1,"aborted":false}`
	for seq := 10; seq <= 11; seq++ {
		if _, err := s.write.ExecContext(ctx, "INSERT INTO events (id, stream, seq, ts, type, data) VALUES (?, ?, ?, ?, 'turn.finished', ?)",
			ulid.Make().String(), "task/"+string(tasks[0].ID), seq, "2026-12-15T12:00:00Z", big); err != nil {
			t.Fatal(err)
		}
	}
	w, err = s.WholeDelivery(ctx, id)
	tasks = w.Tasks
	if err != nil {
		t.Fatal(err)
	}
	const max = 9007199254740991
	if tk := tasks[0].Tokens; tk.Input != max || tk.Output != max || tk.CacheRead != max || tk.CacheWrite != max || tk.Total != max {
		t.Fatalf("tokens %+v, want each at most %d", tk, int64(max))
	}
}

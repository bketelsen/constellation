package store

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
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

// The migration keeps every row of a database of the version before, and the Hub of that version,
// which still runs, goes on with its work beside it. Only then is old work of before the migration
// removed.
func TestRemovalsMigration(t *testing.T) {
	ctx := context.Background()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	now := clock.NewFake(time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC))
	path := filepath.Join(t.TempDir(), "hub.db")
	all := migrations
	defer func() { migrations = all }()
	migrations = all[:slices.Index(all, removalsSQL)]
	old, err := Open(ctx, path, now)
	check(err)
	defer old.Close() //nolint:errcheck // the test is over
	migrations = all

	const machine = "01JF8Z5Y0Q4M3V7K2N6P9R1T3W"
	check(old.AddToken(ctx, Token{ID: machine, Kind: "runner", Name: "r", Hash: []byte("h")}, &Trust{Isolation: project.RunnerIsolationSandbox}))
	// ApplyProject of today also looks at the proposals, which that version did not have.
	web := project.ProjectSpec{Project: "web", Owner: "acme", Repo: "https://example.com/r.git"}
	raw, err := json.Marshal(web)
	check(err)
	check(old.tx(ctx, func(tx *tx) error {
		_, err := old.saveVersion(ctx, tx, api.ProjectVersion{Version: 1, Author: "test", Spec: web}, string(raw), nil)
		return err
	}))
	begin := func(db *Store) (id, lease string) {
		task, err := db.CreateTask(ctx, api.NewTask{Project: "web", AgentID: "coder", Prompt: "Fix.", Model: sidecar.Model{Kind: sidecar.ModelKindScripted, Script: []sidecar.ModelScriptElem{{}}}}, UserStarted)
		check(err)
		offer, err := db.Lease(ctx, task.ID, 1, machine, now.Now().Add(time.Hour))
		check(err)
		return task.ID, string(offer.LeaseID)
	}
	write := func(db *Store, id, lease string, seq int) {
		check(db.AppendTaskEvent(ctx, machine, lease, &events.Event{ID: events.Ulid(ulid.Make().String()), Seq: seq, Stream: taskStream + id,
			TS: now.Now(), Type: events.EventTypeTextDelta, Data: []byte(`{"messageId":"m","delta":"x"}`)}))
	}
	finish := func(db *Store, lease string) {
		check(db.Finish(ctx, machine, &runner.TaskDone{LeaseID: events.Ulid(lease), Status: runner.TaskDoneStatusDone}))
	}
	log := func(db *Store) []Entry {
		entries, err := db.EventsAfter(ctx, 0, nil, 1000)
		check(err)
		return entries
	}

	ended, lease := begin(old)
	for seq := 1; seq <= 3; seq++ {
		write(old, ended, lease, seq)
	}
	finish(old, lease)
	runs, lease := begin(old)
	write(old, runs, lease, 1)
	before := log(old)

	fresh, err := Open(ctx, path, now)
	check(err)
	defer fresh.Close() //nolint:errcheck // the test is over
	same := func(a, b Entry) bool { return a.Pos == b.Pos && a.Event.ID == b.Event.ID }
	if after := log(fresh); !slices.EqualFunc(before, after, same) {
		t.Errorf("the log is %+v, want %+v", after, before)
	}
	if n, err := fresh.LastRemoval(ctx); err != nil || n != 0 {
		t.Errorf("removals of before: %d, %v", n, err)
	}

	// The older Hub goes on: the task that runs, its end, and a new one.
	write(old, runs, lease, 2)
	write(old, runs, lease, 3)
	finish(old, lease)
	next, lease := begin(old)
	write(old, next, lease, 1)
	if n := len(log(old)); n != len(log(fresh)) || n <= len(before) {
		t.Errorf("the older Hub reads %d events, the new one %d", n, len(log(fresh)))
	}

	for range 3 {
		check(fresh.BeginDay(ctx))
	}
	ids, err := fresh.OldTranscripts(ctx, 2)
	if err != nil || !slices.Equal(ids, []string{ended, runs}) {
		t.Fatalf("old are %v, %v, want %v", ids, err, []string{ended, runs})
	}
	for _, id := range ids {
		if n, err := fresh.RemoveTranscript(ctx, id, 100); err != nil || n != 2 {
			t.Errorf("removed %d, %v, want all but the last of 3", n, err)
		}
	}
	if n, err := fresh.RemoveTranscript(ctx, next, 100); n != 0 || err != nil {
		t.Errorf("one event is the last one, and nothing is to be removed: %d, %v", n, err)
	}
}

// A batch of a long transcript reads no more of it than it removes, because all writers wait for it.
func TestRemovalPlan(t *testing.T) {
	ctx := context.Background()
	s, _ := manyTasks(t, 1, 10)
	for _, q := range []string{nextRemoval, removeUntil} {
		rows, err := s.write.QueryContext(ctx, "EXPLAIN QUERY PLAN "+q, "x", 1, 2)
		if err != nil {
			t.Fatal(err)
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
		if all := strings.Join(plan, " | "); !strings.Contains(all, "(stream=? AND pos>? AND pos<?)") || strings.Contains(all, "TEMP B-TREE") || strings.Contains(all, "SCAN events") {
			t.Errorf("%s: %s", q, all)
		}
	}
}

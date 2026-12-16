package store_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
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

var ctx = context.Background()

func open(t *testing.T, path string) *store.Store {
	t.Helper()
	s, err := store.Open(ctx, path, clock.NewFake(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

func appendTo(s *store.Store, stream string) (events.Event, error) {
	return s.Append(ctx, stream, events.EventTypeTaskState, events.TaskStateChange{State: events.TaskStateQueued})
}

// Writers on one stream get every seq once, and a reader that follows the log
// meanwhile sees each event once and each stream in order.
func TestSeqUnderConcurrentWriters(t *testing.T) {
	const writers, each = 8, 50
	s := open(t, filepath.Join(t.TempDir(), "hub.db"))
	var wg sync.WaitGroup
	for w := range writers {
		wg.Go(func() {
			for i := range each {
				if _, err := appendTo(s, fmt.Sprintf("thread/%d", (w+i)%3)); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	var pos int64
	last := map[string]int{}
	for seen := 0; seen < writers*each && !t.Failed(); {
		changed := s.Changed()
		entries, err := s.EventsAfter(ctx, pos, nil, 7)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if e.Pos <= pos || e.Event.Seq != last[e.Event.Stream]+1 {
				t.Fatalf("pos %d after %d: %s has seq %d after %d", e.Pos, pos, e.Event.Stream, e.Event.Seq, last[e.Event.Stream])
			}
			pos, last[e.Event.Stream] = e.Pos, e.Event.Seq
		}
		if seen += len(entries); len(entries) == 0 {
			<-changed
		}
	}
	wg.Wait()
}

func TestLogIsAppendOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "with space?#.db")
	s := open(t, path)
	want, err := appendTo(s, "thread/1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := appendTo(s, "task/1"); err == nil {
		t.Error("the Hub wrote to a stream of a runner")
	}
	if _, err := s.Append(ctx, "thread/1", events.EventTypeTaskState, map[string]string{"state": "asleep"}); err == nil {
		t.Error("the log took an event that the schema forbids")
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("database file: %v, %v, want mode 0600", info, err)
	}

	db, err := sql.Open("sqlite", strings.NewReplacer("?", "%3f", "#", "%23").Replace("file:"+path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // the test is over
	for _, change := range []string{"UPDATE events SET seq = 9", "DELETE FROM events"} {
		if _, err := db.ExecContext(ctx, change); err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Errorf("%s: %v", change, err)
		}
	}
	var mode string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
		t.Errorf("journal mode %q, %v", mode, err)
	}
	got, err := s.EventsAfter(ctx, 0, nil, 10)
	if err != nil || len(got) != 1 || !reflect.DeepEqual(got[0].Event, want) {
		t.Errorf("log is %+v, %v, want %+v", got, err, want)
	}
}

func TestNewerDatabaseIsRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "PRAGMA user_version = 99"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Open(ctx, path, clock.Real{}); err == nil || !strings.Contains(err.Error(), "newer") {
		t.Errorf("got %v", err)
	}
}

func TestTrustIsWhatTheHubRegistered(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.db")
	s := open(t, path)
	want := store.Trust{Isolation: project.RunnerIsolationSandbox, Owners: []string{"acme"}, Projects: []string{"web", "api"}, MaxSlots: 2}
	id := "01JF8Z5Y0Q4M3V7K2N6P9R1T3W"
	if err := s.AddToken(ctx, store.Token{ID: id, Kind: "runner", Name: "a", Hash: []byte("h")}, &want); err != nil {
		t.Fatal(err)
	}
	if err := s.AddToken(ctx, store.Token{ID: "2", Kind: "runner", Name: "a", Hash: []byte("h")}, &want); err == nil {
		t.Error("two runners have one name")
	}
	hello := runner.Hello{RunnerID: events.Ulid(id), Version: "1", Slots: 9, Labels: []project.Label{"isolation:host"}}
	for range 2 { // and again after the hello
		if got, err := open(t, path).Greet(ctx, &hello); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("trust is %+v, %v, want %+v", got, err, want)
		}
	}
	if err := s.Revoke(ctx, "runner", "a"); err != nil {
		t.Fatal(err)
	}
	if err := s.Revoke(ctx, "runner", "a"); !errors.Is(err, store.ErrNoToken) {
		t.Errorf("second revoke: %v", err)
	}
	if got, err := s.Token(ctx, id); err != nil || !got.Revoked {
		t.Errorf("token is %+v, %v", got, err)
	}
}

var taskSpec = runner.TaskSpec{AgentID: "coder", Prompt: "Fix it.", ProjectVersion: 1,
	Model:   sidecar.Model{Kind: sidecar.ModelKindScripted, Script: []sidecar.ModelScriptElem{{}}},
	Project: project.ProjectSpec{Project: "web", Owner: "acme", Repo: "https://example.com/r.git"}}

// save saves a spec, and approves it when it weakens the project.
func save(s *store.Store, spec project.ProjectSpec, author, reason string) (api.ProjectVersion, bool, error) {
	v, created, err := s.ApplyProject(ctx, spec, author, reason)
	waits, ok := errors.AsType[*store.WaitsError](err)
	if !ok {
		return v, created, err
	}
	if err := s.DecideProposal(ctx, string(waits.Proposal.ID), true, store.Machine, ""); err != nil {
		return v, false, err
	}
	v, err = s.Project(ctx, string(spec.Project), 0)
	return v, true, err
}

// newTask is the request for taskSpec's task.
var newTask = api.NewTask{Project: taskSpec.Project.Project, AgentID: taskSpec.AgentID, Model: taskSpec.Model, Prompt: taskSpec.Prompt}

// create saves the project of taskSpec, if it is not there, and queues a task.
func create(s *store.Store) (store.Task, error) {
	if _, _, err := s.ApplyProject(ctx, taskSpec.Project, "laptop", ""); err != nil {
		return store.Task{}, err
	}
	return s.CreateTask(ctx, newTask, store.UserStarted)
}

func TestCreateTaskChecksTheSpec(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "hub.db"))
	if _, _, err := s.ApplyProject(ctx, taskSpec.Project, "laptop", ""); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*api.NewTask){
		"no prompt":       func(n *api.NewTask) { n.Prompt = "" },
		"no such project": func(n *api.NewTask) { n.Project = "other" },
		"too large a one": func(n *api.NewTask) { n.Prompt = strings.Repeat("x", 4<<20) },
	} {
		bad := newTask
		change(&bad)
		if _, err := s.CreateTask(ctx, bad, store.UserStarted); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if _, err := s.CreateTask(ctx, newTask, 7); err == nil {
		t.Error("unknown priority: no error")
	}
	task, err := create(s)
	if err != nil || task.State != events.TaskStateQueued || task.Spec.Prompt != taskSpec.Prompt || task.Spec.Project.Branch != "main" {
		t.Errorf("got %+v, %v", task, err)
	}
	// The project's first version and the one task: the refused tasks left nothing.
	if entries, err := s.EventsAfter(ctx, 0, nil, 10); err != nil || len(entries) != 2 {
		t.Errorf("refused tasks left events: %v, %v", entries, err)
	}
}

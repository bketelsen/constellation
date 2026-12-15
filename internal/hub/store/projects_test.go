package store_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/project"
)

// Versions are append-only in the database itself, and a Hub that starts again
// has them all.
func TestProjectVersionsAreAppendOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.db")
	s := open(t, path)
	spec := taskSpec.Project
	first, created, err := s.ApplyProject(ctx, spec, "laptop", "first")
	if err != nil || !created {
		t.Fatal(created, err)
	}
	spec.Branch = "next"
	second, created, err := s.ApplyProject(ctx, spec, "phone", "")
	if err != nil || !created || second.Version != 2 {
		t.Fatal(second, created, err)
	}

	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // the test is over
	for _, change := range []string{"UPDATE project_versions SET spec = '{}'", "DELETE FROM project_versions"} {
		if _, err := db.ExecContext(ctx, change); err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Errorf("%s: %v", change, err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = open(t, path)
	for version, want := range map[int]any{0: second, 1: first, 2: second} {
		if got, err := s.Project(ctx, "web", version); err != nil || !reflect.DeepEqual(any(got), want) {
			t.Errorf("version %d is %+v, %v, want %+v", version, got, err, want)
		}
	}
	for _, version := range []int{-1, 3} {
		if _, err := s.Project(ctx, "web", version); !errors.Is(err, store.ErrNoProject) {
			t.Errorf("version %d: %v", version, err)
		}
	}
}

// A lease that was decided on an older version of the project is refused, so a
// task never runs on a runner that its spec was not matched with.
func TestLeaseRefusesAnotherVersion(t *testing.T) {
	l := lease(t)
	l.ok(l.reject())
	task, err := create(l.Store)
	l.ok(err)
	spec := taskSpec.Project
	spec.Limits = &project.Limits{Slots: new(3)}
	spec.Runner = &project.Runner{Resources: &project.Resources{Cpus: new(2), MemoryMiB: new(512)}}
	_, _, err = l.ApplyProject(ctx, spec, "laptop", "")
	l.ok(err)

	if _, err := l.Lease(ctx, task.ID, 1, l.runner, l.until()); !errors.Is(err, store.ErrNotQueued) {
		t.Errorf("lease of version 1: %v", err)
	}
	board, err := l.Board(ctx)
	l.ok(err)
	if len(board.Waiting) != 2 {
		t.Fatalf("queue is %+v", board.Waiting)
	}
	// The rejected offer was a first lease, so that task keeps version 1.
	if w := board.Waiting[0]; w.ID != l.task || w.ProjectVersion != 1 || w.ProjectSlots != 0 || w.Needs != (store.Resources{}) {
		t.Errorf("the pinned task is %+v", w)
	}
	if w := board.Waiting[1]; w.ID != task.ID || w.ProjectVersion != 2 || w.ProjectSlots != 3 || w.Needs != (store.Resources{CPUs: 2, MemoryMiB: 512}) {
		t.Errorf("the other task is %+v", w)
	}
	offer, err := l.Lease(ctx, task.ID, 2, l.runner, l.until())
	if err != nil || offer.Spec.ProjectVersion != 2 {
		t.Errorf("lease of version 2: %+v, %v", offer, err)
	}
}

// The largest task that the store takes still fits an offer after its project
// grew as much as it can.
func TestProjectCannotGrowATaskPastAnOffer(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "hub.db"))
	if _, err := create(s); err != nil {
		t.Fatal(err)
	}
	big := newTask
	big.Prompt = strings.Repeat("x", 4<<20-store.MaxProjectBytes-2000)
	task, err := s.CreateTask(ctx, big, store.UserStarted)
	if err != nil {
		t.Fatal(err)
	}
	big.Prompt += strings.Repeat("x", 2000)
	if _, err := s.CreateTask(ctx, big, store.UserStarted); !errors.Is(err, store.ErrSpecTooLarge) {
		t.Errorf("a task without room for its project: %v", err)
	}
	spec := taskSpec.Project
	spec.Repo = strings.Repeat("x", store.MaxProjectBytes-200)
	if _, _, err := s.ApplyProject(ctx, spec, "laptop", ""); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Task(ctx, task.ID); err != nil || got.Spec.ProjectVersion != 2 {
		t.Errorf("the task is at version %d, %v", got.Spec.ProjectVersion, err)
	}
}

// openOld opens a database from before the registry, with the rows that the
// statements add.
func openOld(t *testing.T, rows ...string) *store.Store {
	t.Helper()
	schema, err := os.ReadFile("schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "hub.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range append([]string{string(schema), "PRAGMA user_version = 1"}, rows...) {
		if _, err := db.ExecContext(ctx, step); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(context.Background(), path, clock.NewFake(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// The queued task of an old database keeps the spec that it came with.
func TestOldTaskKeepsItsSpec(t *testing.T) {
	s := openOld(t, `INSERT INTO tasks (id, project_id, project_version, project_slots, owner, agent_id, provider, spec, priority, state, created_at) VALUES
		('01JF8Z5Y0Q4M3V7K2N6P9R1T3W', 'web', 7, 0, 'acme', 'coder', '',
		'{"agentId":"coder","prompt":"Fix it.","projectVersion":7,"model":{"kind":"scripted","script":[{}]},"project":{"project":"web","owner":"acme","repo":"old"}}', 0, 'queued', 0)`)
	if _, _, err := s.ApplyProject(ctx, taskSpec.Project, "laptop", ""); err != nil {
		t.Fatal(err)
	}
	task, err := s.Task(ctx, "01JF8Z5Y0Q4M3V7K2N6P9R1T3W")
	if err != nil || task.Spec.ProjectVersion != 7 || task.Spec.Project.Repo != "old" {
		t.Errorf("the task is %+v, %v", task, err)
	}
}

// The tasks of an old database reserve what their specs ask for, in each state
// and when a queued one gets its lease, so the scheduler does not overbook their
// runner. What is not a whole number from 1 reserves nothing, as does a spec that
// is not JSON, and neither keeps the Hub from opening its database.
func TestOldTasksReserveResources(t *testing.T) {
	task := func(id, resources, state, runner, lease, until string) string {
		return fmt.Sprintf(`INSERT INTO tasks (id, project_id, project_version, project_slots, owner, agent_id, provider, spec, priority, state, runner_id, lease_id, lease_until, created_at) VALUES
			('%s', 'web', 1, 0, 'acme', 'coder', '',
			'{"agentId":"coder","prompt":"Fix it.","projectVersion":1,"model":{"kind":"scripted","script":[{}]},"project":{"project":"web","owner":"acme","repo":"r"%s}}',
			0, '%s', %s, %s, %s, 0)`, id, resources, state, runner, lease, until)
	}
	until := time.Date(2026, 12, 15, 13, 0, 0, 0, time.UTC)
	ms := strconv.FormatInt(until.UnixMilli(), 10)
	s := openOld(t,
		"INSERT INTO tokens (id, kind, name, hash, created_at) VALUES ('r1', 'runner', 'a', x'00', 0)",
		"INSERT INTO runners (id, isolation, allow_owners, allow_projects, max_slots) VALUES ('r1', 'sandbox', '[]', '[]', 0)",
		task("running", `,"runner":{"resources":{"cpus":2,"memoryMiB":1024}}`, "running", "'r1'", "'l1'", ms),
		task("leased", `,"runner":{"resources":{"cpus":1}}`, "leased", "'r1'", "'l2'", ms),
		task("queued", `,"runner":{"resources":{"cpus":4,"memoryMiB":2048}}`, "queued", "NULL", "NULL", "NULL"),
		task("nothing", "", "queued", "NULL", "NULL", "NULL"),
		task("broken", "", "queued", "NULL", "NULL", "NULL"),
		"UPDATE tasks SET spec = '{' WHERE id = 'broken'",
		task("text", `,"runner":{"resources":{"cpus":"two","memoryMiB":"1024"}}`, "running", "'r1'", "'l3'", ms),
		task("half", `,"runner":{"resources":{"cpus":"2","memoryMiB":512}}`, "queued", "NULL", "NULL", "NULL"),
		task("fraction", `,"runner":{"resources":{"cpus":1.5,"memoryMiB":1e300}}`, "queued", "NULL", "NULL", "NULL"),
		task("huge", `,"runner":{"resources":{"cpus":99999999999999999999,"memoryMiB":9223372036854775807}}`, "queued", "NULL", "NULL", "NULL"),
		task("negative", `,"runner":{"resources":{"cpus":-1,"memoryMiB":true}}`, "queued", "NULL", "NULL", "NULL"),
		task("nested", `,"runner":{"resources":{"cpus":[1],"memoryMiB":{"a":1}}}`, "queued", "NULL", "NULL", "NULL"),
		task("null", `,"runner":{"resources":{"cpus":null}}`, "queued", "NULL", "NULL", "NULL"),
		task("list", `,"runner":[1]`, "queued", "NULL", "NULL", "NULL"))

	b, err := s.Board(ctx)
	if err != nil {
		t.Fatal(err)
	}
	needs := map[string]store.Resources{}
	for _, w := range b.Waiting {
		needs[w.ID] = w.Needs
	}
	if want := map[string]store.Resources{"queued": {MemoryMiB: 2048, CPUs: 4}, "nothing": {}, "broken": {},
		"half": {MemoryMiB: 512}, "fraction": {}, "huge": {}, "negative": {}, "nested": {}, "null": {}, "list": {}}; !reflect.DeepEqual(needs, want) {
		t.Errorf("the queued tasks need %v, want %v", needs, want)
	}
	if got, want := b.Usage.Reserved["r1"], (store.Resources{MemoryMiB: 1024, CPUs: 3}); got != want {
		t.Errorf("the runner has reserved %v, want %v", got, want)
	}

	if _, err := s.Lease(ctx, "queued", 1, "r1", until); err != nil {
		t.Fatal(err)
	}
	if b, err = s.Board(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := b.Usage.Reserved["r1"], (store.Resources{MemoryMiB: 3072, CPUs: 7}); got != want {
		t.Errorf("after the lease the runner has reserved %v, want %v", got, want)
	}
}

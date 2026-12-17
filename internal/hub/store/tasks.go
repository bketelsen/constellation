package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/bketelsen/constellation/internal/runnerproto"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	pproject "github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
	"github.com/bketelsen/constellation/pkg/wire"
)

// Priority orders the queue; a lower one runs first.
type Priority int

// The priorities of design section 7.
const (
	// OwnerWaits is for what the owner waits for on the page. It runs before all of design section 7.
	OwnerWaits Priority = iota - 1
	UserStarted
	ChiefDelegated
	Scheduled
)

var (
	// ErrNoTask is returned for a task id the store does not have.
	ErrNoTask = errors.New("no such task")
	// ErrFinished is returned for a change to a task that has ended.
	ErrFinished = errors.New("the task has already ended")
	// ErrNotQueued is returned when a task can no longer be leased.
	ErrNotQueued = errors.New("the task is not queued, its project changed, its provider is paused, its time is over, or the runner is revoked")
	// ErrUnreadable is returned for a task row whose stored spec or artifacts
	// cannot be read. The task cannot run, and the scheduler must not let it
	// hold up the queue.
	ErrUnreadable = errors.New("the stored task cannot be read")
	// ErrSpecTooLarge is returned for a task that no lease offer can carry.
	ErrSpecTooLarge = errors.New("the task is too large for a lease offer")
)

// maxSpecBytes leaves room for the rest of the offer that carries the spec.
const maxSpecBytes = runnerproto.MaxMessageBytes - 1<<10

const specCacheLimit = 1024

// specCache keeps decoded task specs by task id and the exact stored JSON they
// came from. A stored row that changed (including a corrupt edit) misses and is
// decoded again, so the cache never hides an unreadable task. The limit bounds
// memory; the whole map is dropped when it fills.
type specCache struct {
	mu      sync.Mutex
	entries map[string]specCacheEntry
}

type specCacheEntry struct {
	raw  string
	spec runner.TaskSpec
}

func (s *Store) decodeSpec(id, raw string) (runner.TaskSpec, error) {
	s.specs.mu.Lock()
	if e, ok := s.specs.entries[id]; ok && e.raw == raw {
		s.specs.mu.Unlock()
		return e.spec, nil
	}
	s.specs.mu.Unlock()
	var spec runner.TaskSpec
	if err := wire.Runner.Decode([]byte(raw), &spec); err != nil {
		s.specs.mu.Lock()
		delete(s.specs.entries, id)
		s.specs.mu.Unlock()
		return runner.TaskSpec{}, err
	}
	s.specs.mu.Lock()
	if s.specs.entries == nil {
		s.specs.entries = map[string]specCacheEntry{}
	}
	if len(s.specs.entries) >= specCacheLimit {
		clear(s.specs.entries)
	}
	s.specs.entries[id] = specCacheEntry{raw: raw, spec: spec}
	s.specs.mu.Unlock()
	return spec, nil
}

// Task is one row of the task table.
type Task struct {
	ID       string
	Spec     runner.TaskSpec
	Priority Priority
	State    events.TaskState
	// Reason says why a queued task waits or why it ended without a result.
	Reason string
	// Attempts counts leases, without the ones a runner rejected.
	Attempts   int
	Cancelling bool
	RunnerID   string
	LeaseID    string
	LeaseUntil time.Time
	Summary    string
	Artifacts  []string
	// Result is what a step of a delivery ended with, if it has one.
	Result *runner.StepResult
	// Limited says that the task failed because its model's plan or key had reached its
	// limit. No task of that provider starts for a while, see Pauses.
	Limited   bool
	CreatedAt time.Time
}

// Provider names what a model is used through, for the limits of it: the model provider, or
// the vendor's program, which has a plan of its own. It is "" for the scripted model.
func Provider(m sidecar.Model) string {
	switch {
	case m.Provider != nil:
		return *m.Provider
	case m.Kind == sidecar.ModelKindClaude, m.Kind == sidecar.ModelKindCodex:
		return string(m.Kind)
	}
	return ""
}

// CreateTask puts a task at the end of the queue of its priority, with the
// current version of its project. Until its first lease it follows the project.
func (s *Store) CreateTask(ctx context.Context, n api.NewTask, p Priority) (Task, error) {
	var id string
	err := s.tx(ctx, func(tx *tx) (err error) {
		id, err = s.createTask(ctx, tx, n, nil, p)
		return err
	})
	if err != nil {
		return Task{}, err
	}
	return s.Task(ctx, id)
}

func (s *Store) createTask(ctx context.Context, tx *tx, n api.NewTask, step *runner.Step, p Priority) (string, error) {
	if p < OwnerWaits || p > Scheduled {
		return "", fmt.Errorf("unknown priority %d", p)
	}
	provider := Provider(n.Model)
	id := ulid.Make().String()
	current, err := currentProject(ctx, tx, string(n.Project))
	if err != nil {
		return "", err
	}
	spec := runner.TaskSpec{AgentID: n.AgentID, Model: n.Model, Prompt: n.Prompt, Project: current.Spec, ProjectVersion: current.Version, Step: step}
	raw, err := json.Marshal(spec)
	if err != nil {
		return "", err
	}
	if size := len(raw) - len(current.raw) + MaxProjectBytes; size > maxSpecBytes {
		return "", fmt.Errorf("%w: %d bytes with room for its project, the most is %d", ErrSpecTooLarge, size, maxSpecBytes)
	}
	if err := wire.Runner.Decode(raw, &spec); err != nil {
		return "", err
	}
	need := needsOf(spec.Project)
	_, err = tx.ExecContext(ctx, `INSERT INTO tasks (id, project_id, project_version, project_slots, memory_mib, cpus, pinned, owner, agent_id, provider, spec, priority, state, created_at)
		VALUES (?, ?, ?, ?, ?, ?, 0, ?, ?, ?, ?, ?, 'queued', ?)`, id, string(spec.Project.Project), spec.ProjectVersion, slotsOf(spec.Project),
		need.MemoryMiB, need.CPUs, string(spec.Project.Owner), spec.AgentID, provider, string(raw), int(p), s.clock.Now().UnixMilli())
	if err != nil {
		return "", err
	}
	return id, s.report(ctx, tx, id, events.TaskStateQueued, "")
}

// report writes the task.state event that goes with a change of a task.
func (s *Store) report(ctx context.Context, tx *tx, taskID string, state events.TaskState, reason string) error {
	change := events.TaskStateChange{State: state}
	if reason != "" {
		change.Reason = &reason
	}
	_, err := s.append(ctx, tx, stateStream+taskID, events.EventTypeTaskState, change)
	return err
}

// Task returns one task. The returned Spec shares its slices with the spec
// cache; callers must not modify it.
func (s *Store) Task(ctx context.Context, id string) (Task, error) {
	tasks, err := s.tasks(ctx, "WHERE id = ?", id)
	if err == nil && len(tasks) == 0 {
		err = ErrNoTask
	}
	if err != nil {
		return Task{}, err
	}
	return tasks[0], nil
}

// OpenTasks returns the tasks that have not ended: first those that hold a
// slot, then the queue in the order it runs, each with the reason it waits.
func (s *Store) OpenTasks(ctx context.Context) ([]Task, error) {
	return s.tasks(ctx, "LEFT JOIN queue ON task_id = id WHERE state NOT IN ('done', 'failed', 'cancelled') ORDER BY state = 'queued', run_order, ord")
}

// TaskSummaries returns the tasks that have not ended, oldest first, as the summaries that
// the API shows. It reads the columns of the table and never the spec, so a task with a large
// prompt costs the Hub no memory here and nothing enters the spec cache.
func (s *Store) TaskSummaries(ctx context.Context) ([]api.TaskSummary, error) {
	list, _, err := s.taskSummaries(ctx, false, "WHERE state NOT IN ('done', 'failed', 'cancelled') ORDER BY created_at, id")
	return list, err
}

// TaskSummary returns one task as TaskSummaries does, and whether it is a step of a delivery.
// Only this one-task read looks for the marker, which makes SQLite read the stored spec of that
// task; the list does not.
func (s *Store) TaskSummary(ctx context.Context, id string) (api.TaskSummary, bool, error) {
	list, steps, err := s.taskSummaries(ctx, true, "WHERE id = ?", id)
	if err == nil && len(list) == 0 {
		err = ErrNoTask
	}
	if err != nil {
		return api.TaskSummary{}, false, err
	}
	return list[0], steps[0], nil
}

// taskSummaries has SQLite look for the step marker in the stored spec when withStep is set,
// so the spec itself does not leave the database. Without it the spec column is not touched.
func (s *Store) taskSummaries(ctx context.Context, withStep bool, where string, args ...any) ([]api.TaskSummary, []bool, error) {
	step := "0"
	if withStep {
		step = "json_type(spec, '$.step') IS NOT NULL AND spec ->> '$.step.kind' NOT IN ('refine', 'look')"
	}
	rows, err := s.read.QueryContext(ctx, `SELECT id, project_id, state, reason, cancelling, created_at, `+step+` FROM tasks `+where, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err reports a failed read
	list := []api.TaskSummary{}
	var steps []bool
	for rows.Next() {
		var t api.TaskSummary
		var id, project, reason string
		var created int64
		var step bool
		if err := rows.Scan(&id, &project, &t.State, &reason, &t.Cancelling, &created, &step); err != nil {
			return nil, nil, err
		}
		// The column stays set when a task ends, because the leases use it; the API says
		// that a task that has ended is not being cancelled.
		t.Cancelling = t.Cancelling && t.State != events.TaskStateDone && t.State != events.TaskStateFailed && t.State != events.TaskStateCancelled
		t.ID, t.Project, t.CreatedAt = events.Ulid(id), pproject.Name(project), time.UnixMilli(created).UTC()
		if reason != "" {
			t.Reason = &reason
		}
		list = append(list, t)
		steps = append(steps, step)
	}
	return list, steps, rows.Err()
}

func (s *Store) tasks(ctx context.Context, where string, args ...any) ([]Task, error) {
	rows, err := s.read.QueryContext(ctx, `SELECT id, spec, priority, state, reason, attempts, cancelling, coalesce(runner_id, ''),
		coalesce(lease_id, ''), coalesce(lease_until, 0), summary, artifacts, coalesce(result, ''), limited, created_at FROM tasks `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err reports a failed read
	var out []Task
	for rows.Next() {
		var t Task
		var spec, artifacts, result string
		var until, created int64
		if err := rows.Scan(&t.ID, &spec, &t.Priority, &t.State, &t.Reason, &t.Attempts, &t.Cancelling, &t.RunnerID,
			&t.LeaseID, &until, &t.Summary, &artifacts, &result, &t.Limited, &created); err != nil {
			return nil, err
		}
		var err error
		if t.Spec, err = s.decodeSpec(t.ID, spec); err != nil {
			return nil, fmt.Errorf("%w: task %s: %v", ErrUnreadable, t.ID, err)
		}
		if t.Artifacts, err = parseList(artifacts); err != nil {
			return nil, fmt.Errorf("%w: task %s: %v", ErrUnreadable, t.ID, err)
		}
		if result != "" {
			t.Result = new(runner.StepResult)
			if err := wire.Runner.Decode([]byte(result), t.Result); err != nil {
				return nil, fmt.Errorf("%w: task %s: %v", ErrUnreadable, t.ID, err)
			}
		}
		if until > 0 {
			t.LeaseUntil = time.UnixMilli(until).UTC()
		}
		t.CreatedAt = time.UnixMilli(created).UTC()
		out = append(out, t)
	}
	return out, rows.Err()
}

// FailTask ends a queued task that the Hub cannot run, and records why. A task
// that is no longer queued is left alone.
func (s *Store) FailTask(ctx context.Context, taskID, reason string) error {
	reason = clip(reason)
	return s.tx(ctx, func(tx *tx) error {
		changed, err := update(ctx, tx, "UPDATE tasks SET state = 'failed', reason = ?, runner_id = NULL, lease_id = NULL, lease_until = NULL WHERE id = ? AND state = 'queued'", reason, taskID)
		if err != nil || !changed {
			return err
		}
		return s.report(ctx, tx, taskID, events.TaskStateFailed, reason)
	})
}

// SetReason records why a queued task waits. The same reason again writes nothing.
func (s *Store) SetReason(ctx context.Context, taskID, reason string) error {
	return s.tx(ctx, func(tx *tx) error {
		changed, err := update(ctx, tx, "UPDATE tasks SET reason = ?1 WHERE id = ?2 AND state = 'queued' AND reason <> ?1", reason, taskID)
		if err != nil || !changed {
			return err
		}
		return s.report(ctx, tx, taskID, events.TaskStateQueued, reason)
	})
}

// Cancel ends a queued task at once. A task that a runner holds is marked, and
// keeps its slot until the runner confirms or its lease ends; Cancel then
// returns that lease.
func (s *Store) Cancel(ctx context.Context, taskID string) (runnerID, leaseID string, err error) {
	err = s.tx(ctx, func(tx *tx) (err error) {
		runnerID, leaseID, err = s.cancel(ctx, tx, taskID)
		return err
	})
	return runnerID, leaseID, err
}

func (s *Store) cancel(ctx context.Context, tx *tx, taskID string) (runnerID, leaseID string, err error) {
	var state events.TaskState
	err = tx.QueryRowContext(ctx, "SELECT state, coalesce(runner_id, ''), coalesce(lease_id, '') FROM tasks WHERE id = ?", taskID).
		Scan(&state, &runnerID, &leaseID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", "", ErrNoTask
	case err != nil:
		return "", "", err
	case state == events.TaskStateQueued:
		return runnerID, leaseID, s.release(ctx, tx, taskID, events.TaskStateCancelled, "")
	case state == events.TaskStateLeased || state == events.TaskStateRunning || state == events.TaskStateGated:
		_, err := update(ctx, tx, "UPDATE tasks SET cancelling = 1 WHERE id = ?", taskID)
		return runnerID, leaseID, err
	}
	return runnerID, leaseID, ErrFinished
}

// release takes a task away from its runner, if it has one: any later message
// about that lease is refused, because nothing knows its id any more.
func (s *Store) release(ctx context.Context, tx *tx, taskID string, state events.TaskState, reason string) error {
	_, err := update(ctx, tx, "UPDATE tasks SET state = ?, reason = ?, runner_id = NULL, lease_id = NULL, lease_until = NULL WHERE id = ?",
		string(state), reason, taskID)
	if err != nil {
		return err
	}
	return s.report(ctx, tx, taskID, state, reason)
}

// update runs a statement and reports whether it changed a row.
func update(ctx context.Context, tx *tx, query string, args ...any) (bool, error) {
	res, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// clip keeps a reason short enough for a list.
func clip(s string) string {
	if len(s) > 1000 {
		s = strings.ToValidUTF8(s[:1000], "") + "…"
	}
	return s
}

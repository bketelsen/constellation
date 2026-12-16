package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/bketelsen/constellation/internal/runnerproto"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

var (
	// ErrLeaseLost is returned for a lease that the runner does not hold: it
	// expired, the task ended, or it never was this runner's.
	ErrLeaseLost = errors.New("lease lost")
	// ErrBadEvent is returned for an event that breaks the order of its stream,
	// or that this runner may not write.
	ErrBadEvent = errors.New("bad event")
)

// overdue says which leases are over, for the sweep and for every message about
// a lease. Its argument is the Hub's time in Unix milliseconds. A lease is over
// from the moment it ends.
const overdue = "lease_until <= ?"

// Minute is the window of the provider rate limit.
const Minute = time.Minute

// Waiting is a queued task as the scheduler sees it.
type Waiting struct {
	ID, Owner, Project, Provider, Reason string
	// ProjectVersion is the version that the rest of the row comes from.
	ProjectVersion int
	// ProjectSlots is the limit in the project spec, 0 for none.
	ProjectSlots int
	// Needs is what the task reserves on its runner.
	Needs Resources
}

// Usage counts the slots that tasks hold.
type Usage struct {
	Global                    int
	Owners, Projects, Runners map[string]int
	// Reserved is what the tasks on each runner asked for.
	Reserved map[string]Resources
	// Starts are the task starts of each provider in the last Minute, oldest first.
	Starts map[string][]time.Time
	// Paused are the providers whose limit is reached, with the time to try them again.
	Paused map[string]time.Time
}

// Board is what one scheduler pass decides on.
type Board struct {
	Waiting []Waiting // in the order they run
	Usage   Usage
	// NextExpiry is the first end of a lease, zero without leases.
	NextExpiry time.Time
	// Drain is the drain that is on, if Draining.
	Drain    Drain
	Draining bool
}

// ProjectKey names a project in Usage.
func ProjectKey(owner, project string) string { return owner + "/" + project }

// Board reads the queue and the slots in use at one moment.
func (s *Store) Board(ctx context.Context) (b Board, err error) {
	b.Usage = Usage{Owners: map[string]int{}, Projects: map[string]int{}, Runners: map[string]int{}, Reserved: map[string]Resources{}, Starts: map[string][]time.Time{}}
	t, err := s.read.BeginTx(ctx, nil)
	if err != nil {
		return b, err
	}
	defer t.Rollback() //nolint:errcheck // a read has nothing to undo
	scan := func(query string, args []any, row func(*sql.Rows) error) {
		if err != nil {
			return
		}
		var rows *sql.Rows
		if rows, err = t.QueryContext(ctx, query, args...); err != nil {
			return
		}
		for err == nil && rows.Next() {
			err = row(rows)
		}
		err = errors.Join(err, rows.Err(), rows.Close())
	}
	scan("SELECT id, owner, project_id, provider, reason, project_version, project_slots, memory_mib, cpus FROM tasks JOIN queue ON task_id = id ORDER BY run_order", nil, func(r *sql.Rows) error {
		var w Waiting
		err := r.Scan(&w.ID, &w.Owner, &w.Project, &w.Provider, &w.Reason, &w.ProjectVersion, &w.ProjectSlots, &w.Needs.MemoryMiB, &w.Needs.CPUs)
		b.Waiting = append(b.Waiting, w)
		return err
	})
	scan("SELECT owner, project_id, runner_id, memory_mib, cpus, lease_until FROM tasks WHERE lease_until IS NOT NULL ORDER BY lease_until DESC", nil, func(r *sql.Rows) error {
		var w Waiting
		var runnerID string
		var until int64
		err := r.Scan(&w.Owner, &w.Project, &runnerID, &w.Needs.MemoryMiB, &w.Needs.CPUs, &until)
		b.Usage.Take(w, runnerID)
		b.NextExpiry = time.UnixMilli(until)
		return err
	})
	scan("SELECT provider, at FROM provider_starts WHERE at > ? ORDER BY at", []any{s.clock.Now().Add(-Minute).UnixMilli()}, func(r *sql.Rows) error {
		var provider string
		var at int64
		err := r.Scan(&provider, &at)
		b.Usage.Starts[provider] = append(b.Usage.Starts[provider], time.UnixMilli(at))
		return err
	})
	if err == nil {
		b.Usage.Paused, err = s.pauses(ctx, t)
	}
	if err == nil {
		b.Drain, b.Draining, err = drain(ctx, t, s.clock.Now())
	}
	return b, err
}

// How long a provider stays paused. A runner may not know when its limit ends, and a limit
// can end early, so a pause is never longer than maxPause: then one task tries again.
const (
	minPause = time.Minute
	maxPause = 6 * time.Hour
)

// Pauses returns the providers that no task may use now, each with the time to try it
// again.
func (s *Store) Pauses(ctx context.Context) (map[string]time.Time, error) {
	return s.pauses(ctx, s.read)
}

func (s *Store) pauses(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) (map[string]time.Time, error) {
	rows, err := q.QueryContext(ctx, "SELECT provider, until FROM provider_pauses WHERE until > ?", s.clock.Now().UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err reports a failed read
	all := map[string]time.Time{}
	for rows.Next() {
		var provider string
		var until int64
		if err := rows.Scan(&provider, &until); err != nil {
			return nil, err
		}
		all[provider] = time.UnixMilli(until).UTC()
	}
	return all, rows.Err()
}

// pause keeps the provider of a task from new tasks. It returns false for a task without
// one.
func (s *Store) pause(ctx context.Context, tx *tx, taskID string, length time.Duration) (bool, error) {
	var provider string
	if err := tx.QueryRowContext(ctx, "SELECT provider FROM tasks WHERE id = ?", taskID).Scan(&provider); err != nil || provider == "" {
		return false, err
	}
	_, err := s.pauseProvider(ctx, tx, provider, length)
	return err == nil, err
}

// pauseProvider keeps a provider from new tasks and returns until when, in milliseconds.
func (s *Store) pauseProvider(ctx context.Context, tx *tx, provider string, length time.Duration) (until int64, err error) {
	err = tx.QueryRowContext(ctx, `INSERT INTO provider_pauses VALUES (?, ?)
		ON CONFLICT (provider) DO UPDATE SET until = max(until, excluded.until) RETURNING until`, provider, s.clock.Now().Add(min(max(length, minPause), maxPause)).UnixMilli()).Scan(&until)
	return until, err
}

// Take counts one more running task.
func (u *Usage) Take(w Waiting, runnerID string) {
	u.Global++
	u.Owners[w.Owner]++
	u.Projects[ProjectKey(w.Owner, w.Project)]++
	u.Runners[runnerID]++
	r := u.Reserved[runnerID]
	u.Reserved[runnerID] = Resources{r.MemoryMiB + w.Needs.MemoryMiB, r.CPUs + w.Needs.CPUs}
}

// Lease gives a queued task to a runner until a moment and returns the offer to
// send, without its leaseTtlMs. The first lease pins the task to the version of
// its project: no later version and no later lease changes it. version is the
// one that the caller matched with the runner; when the project changed since,
// the answer is ErrNotQueued. It is the same when the time for a step of a delivery is over:
// the delivery then ends the task. It is also ErrNotQueued while a drain is on, also when the
// drain started after the caller read the board.
func (s *Store) Lease(ctx context.Context, taskID string, version int, runnerID string, until time.Time) (runner.LeaseOffer, error) {
	leaseID := ulid.Make().String()
	err := s.tx(ctx, func(tx *tx) error {
		ok, err := update(ctx, tx, `UPDATE tasks SET state = 'leased', pinned = 1, reason = '', attempts = attempts + 1, runner_id = ?1, lease_id = ?2, lease_until = ?3
			WHERE id = ?4 AND state = 'queued' AND project_version = ?5 AND EXISTS (SELECT 1 FROM tokens WHERE id = ?1 AND revoked_at IS NULL)
			AND NOT EXISTS (SELECT 1 FROM provider_pauses WHERE provider = tasks.provider AND until > ?6)
			AND NOT EXISTS (SELECT 1 FROM deliveries WHERE task_id = tasks.id AND until <= ?6)
			AND NOT EXISTS (SELECT 1 FROM drain WHERE until > ?6)`,
			runnerID, leaseID, until.UnixMilli(), taskID, version, s.clock.Now().UnixMilli())
		if err != nil {
			return err
		}
		if !ok {
			return ErrNotQueued
		}
		now := s.clock.Now()
		if _, err := update(ctx, tx, "DELETE FROM provider_starts WHERE at <= ?", now.Add(-Minute).UnixMilli()); err != nil {
			return err
		}
		if _, err := update(ctx, tx, "INSERT INTO provider_starts SELECT lease_id, provider, ? FROM tasks WHERE id = ? AND provider <> ''", now.UnixMilli(), taskID); err != nil {
			return err
		}
		return s.report(ctx, tx, taskID, events.TaskStateLeased, "")
	})
	if err != nil {
		return runner.LeaseOffer{}, err
	}
	t, err := s.Task(ctx, taskID)
	if err != nil {
		return runner.LeaseOffer{}, err
	}
	offer := runner.LeaseOffer{TaskID: events.Ulid(taskID), LeaseID: events.Ulid(leaseID), Attempt: t.Attempts, Spec: t.Spec}
	err = s.read.QueryRowContext(ctx, "SELECT coalesce(max(seq), 0) FROM events WHERE stream = ?", taskStream+taskID).Scan(&offer.LastSeq)
	return offer, err
}

// Offers returns the offers that a runner has not accepted yet, for a runner
// that just connected. The Hub sends them again so a connection that dropped
// after the lease was stored does not hold the task until its lease ends. A
// task cancelled while the runner was away is not offered again: it ends when
// its lease runs out.
func (s *Store) Offers(ctx context.Context, runnerID string, now time.Time) ([]runner.LeaseOffer, error) {
	rows, err := s.read.QueryContext(ctx, `SELECT id, lease_id, attempts, spec, lease_until,
		coalesce((SELECT max(seq) FROM events WHERE stream = 'task/' || tasks.id), 0)
		FROM tasks WHERE state = 'leased' AND cancelling = 0 AND runner_id = ? AND lease_until > ? ORDER BY priority, ord`, runnerID, now.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err reports a failed read
	var offers []runner.LeaseOffer
	for rows.Next() {
		var taskID, leaseID, spec string
		var attempts int
		var until int64
		var lastSeq int
		if err := rows.Scan(&taskID, &leaseID, &attempts, &spec, &until, &lastSeq); err != nil {
			return nil, err
		}
		taskSpec, err := s.decodeSpec(taskID, spec)
		if err != nil {
			return nil, fmt.Errorf("%w: task %s: %v", ErrUnreadable, taskID, err)
		}
		offers = append(offers, runner.LeaseOffer{
			TaskID: events.Ulid(taskID), LeaseID: events.Ulid(leaseID), Attempt: attempts,
			LeaseTtlMs: int(until - now.UnixMilli()), LastSeq: lastSeq, Spec: taskSpec,
		})
	}
	return offers, rows.Err()
}

// held is the task of a lease. Not live: its runner finished it.
type held struct {
	taskID     string
	live       bool
	cancelling bool
	state      events.TaskState
}

// find returns ErrLeaseLost also for a lease that is over but that Expire has
// not ended yet. Expire alone decides what becomes of the task.
func (s *Store) find(ctx context.Context, tx *tx, runnerID, leaseID string) (h held, err error) {
	err = tx.QueryRowContext(ctx, "SELECT id, lease_until IS NOT NULL, cancelling, state FROM tasks WHERE lease_id = ? AND runner_id = ? AND (lease_until IS NULL OR NOT "+overdue+")",
		leaseID, runnerID, s.clock.Now().UnixMilli()).
		Scan(&h.taskID, &h.live, &h.cancelling, &h.state)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrLeaseLost
	}
	return h, err
}

// Accept marks a leased task as running and extends its lease. It reports
// whether the task should be cancelled. A repeat is harmless.
func (s *Store) Accept(ctx context.Context, runnerID, leaseID string, until time.Time) (cancelling bool, err error) {
	err = s.tx(ctx, func(tx *tx) error {
		h, err := s.find(ctx, tx, runnerID, leaseID)
		if err != nil || !h.live {
			return err
		}
		cancelling = h.cancelling
		if _, err := update(ctx, tx, "UPDATE tasks SET lease_until = ?, state = iif(state = 'leased', 'running', state) WHERE id = ?", until.UnixMilli(), h.taskID); err != nil {
			return err
		}
		if h.state != events.TaskStateLeased {
			return nil
		}
		return s.report(ctx, tx, h.taskID, events.TaskStateRunning, "")
	})
	return cancelling, err
}

// Reject puts an offered task back in its place in the queue. The attempt does
// not count. It returns the task's id.
func (s *Store) Reject(ctx context.Context, runnerID, leaseID, reason string) (taskID string, err error) {
	err = s.tx(ctx, func(tx *tx) error {
		h, err := s.find(ctx, tx, runnerID, leaseID)
		if err != nil {
			return err
		}
		if taskID = h.taskID; h.state != events.TaskStateLeased {
			return ErrLeaseLost
		}
		if _, err := update(ctx, tx, "DELETE FROM provider_starts WHERE lease_id = ?", leaseID); err != nil {
			return err
		}
		if _, err := update(ctx, tx, "UPDATE tasks SET attempts = attempts - 1 WHERE id = ?", taskID); err != nil {
			return err
		}
		if h.cancelling {
			return s.release(ctx, tx, taskID, events.TaskStateCancelled, "")
		}
		return s.release(ctx, tx, taskID, events.TaskStateQueued, clip("runner rejected it: "+reason))
	})
	return taskID, err
}

// Heartbeat extends the leases that a runner still works on. It returns those
// that it lost, and those whose task should be cancelled.
func (s *Store) Heartbeat(ctx context.Context, runnerID string, leaseIDs []events.Ulid, until time.Time) (lost, cancelling []events.Ulid, err error) {
	err = s.tx(ctx, func(tx *tx) error {
		if _, err := update(ctx, tx, "UPDATE runners SET last_seen = ? WHERE id = ?", s.clock.Now().UnixMilli(), runnerID); err != nil {
			return err
		}
		for _, id := range leaseIDs {
			h, err := s.find(ctx, tx, runnerID, string(id))
			if errors.Is(err, ErrLeaseLost) {
				lost = append(lost, id)
				continue
			}
			if err != nil {
				return err
			}
			if !h.live {
				continue // finished; the runner has not read the task.ack yet
			}
			if _, err := update(ctx, tx, "UPDATE tasks SET lease_until = ? WHERE id = ?", until.UnixMilli(), h.taskID); err != nil {
				return err
			}
			if h.cancelling {
				cancelling = append(cancelling, id)
			}
		}
		return nil
	})
	return lost, cancelling, err
}

// eventRequest is one AppendTaskEvent waiting for the batch transaction.
type eventRequest struct {
	ctx               context.Context
	runnerID, leaseID string
	ev                events.Event
	done              chan error
	err               error
}

// AppendTaskEvent stores one event of a runner under its lease. The seq must be
// the next one; a repeat of a stored event changes nothing. A runner may
// write only the types that runnerproto.RunnerMayWrite names.
//
// Concurrent calls share one transaction and one disk sync, so a burst of
// events from several runners costs one commit. Each request keeps its own
// result: an event the store refuses does not roll back the others. The batch
// drain runs in its own goroutine, so a caller returns when its own batch
// commits and does not wait for later batches.
func (s *Store) AppendTaskEvent(ctx context.Context, runnerID, leaseID string, ev *events.Event) error {
	req := &eventRequest{ctx: ctx, runnerID: runnerID, leaseID: leaseID, ev: *ev, done: make(chan error, 1)}
	s.appendMu.Lock()
	s.pending = append(s.pending, req)
	leader := !s.batching
	if leader {
		s.batching = true
	}
	s.appendMu.Unlock()
	if s.enqueueHook != nil {
		s.enqueueHook(req)
	}
	if leader {
		go s.runEventBatches()
	}
	return <-req.done
}

// runEventBatches drains the calls that arrived while the previous transaction
// ran into one transaction, until none is waiting. It runs apart from every
// caller's handler, so a busy queue cannot hold up one runner's ack or
// heartbeat.
func (s *Store) runEventBatches() {
	for {
		s.appendMu.Lock()
		batch := s.pending
		s.pending = nil
		if len(batch) == 0 {
			s.batching = false
			s.appendMu.Unlock()
			return
		}
		s.appendMu.Unlock()
		s.commitEventBatch(batch)
		for _, req := range batch {
			req.done <- req.err
		}
	}
}

func (s *Store) commitEventBatch(batch []*eventRequest) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	err := s.txLocked(context.Background(), func(tx *tx) error {
		for _, req := range batch {
			if err := req.ctx.Err(); err != nil {
				req.err = err
				continue
			}
			if _, err := tx.ExecContext(context.Background(), "SAVEPOINT event"); err != nil {
				return fmt.Errorf("open event savepoint: %w", err)
			}
			req.err = s.appendTaskEvent(context.Background(), tx, req.runnerID, req.leaseID, &req.ev)
			if req.err != nil {
				if _, err := tx.ExecContext(context.Background(), "ROLLBACK TO event"); err != nil {
					return fmt.Errorf("roll back event savepoint: %w", err)
				}
			}
			if _, err := tx.ExecContext(context.Background(), "RELEASE event"); err != nil {
				return fmt.Errorf("release event savepoint: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		for _, req := range batch {
			if req.err == nil {
				req.err = err
			}
		}
	}
}

// AppendTaskEvents stores a batch of events of one lease in one transaction:
// either all are stored or none is. A repeat of a stored event changes
// nothing. The events are applied in order, so each seq must be the next one.
func (s *Store) AppendTaskEvents(ctx context.Context, runnerID, leaseID string, evs []events.Event) error {
	if len(evs) == 0 {
		return nil
	}
	return s.tx(ctx, func(tx *tx) error {
		for i := range evs {
			if err := s.appendTaskEvent(ctx, tx, runnerID, leaseID, &evs[i]); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) appendTaskEvent(ctx context.Context, tx *tx, runnerID, leaseID string, ev *events.Event) error {
	h, err := s.find(ctx, tx, runnerID, leaseID)
	if err != nil {
		return err
	}
	if ev.Stream != taskStream+h.taskID {
		return fmt.Errorf("%w: stream %s is not the task's", ErrBadEvent, ev.Stream)
	}
	if !runnerproto.RunnerMayWrite(ev.Type) {
		return fmt.Errorf("%w: a runner may not write %s", ErrBadEvent, ev.Type)
	}
	last, err := lastSeq(ctx, tx, ev.Stream)
	if err != nil {
		return err
	}
	var known string // where this id is in the log
	err = tx.QueryRowContext(ctx, "SELECT stream || ' ' || seq FROM events WHERE id = ?", string(ev.ID)).Scan(&known)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	switch {
	case known == fmt.Sprintf("%s %d", ev.Stream, ev.Seq):
		return nil
	case known != "":
		return fmt.Errorf("%w: id %s is already at %s", ErrBadEvent, ev.ID, known)
	case !h.live:
		return ErrLeaseLost
	case ev.Seq != last+1:
		return fmt.Errorf("%w: seq %d, want %d", ErrBadEvent, ev.Seq, last+1)
	}
	return insert(ctx, tx, ev)
}

// CheckLease returns ErrLeaseLost unless the runner holds the lease.
func (s *Store) CheckLease(ctx context.Context, runnerID, leaseID string) error {
	return s.tx(ctx, func(tx *tx) error {
		h, err := s.find(ctx, tx, runnerID, leaseID)
		if err == nil && !h.live {
			err = ErrLeaseLost
		}
		return err
	})
}

// LeasedStep returns the step that the runner holds the lease of, or ErrLeaseLost. A
// step that someone has cancelled counts as lost. nil is a task that is no step.
func (s *Store) LeasedStep(ctx context.Context, runnerID, leaseID string) (step *runner.Step, err error) {
	err = s.tx(ctx, func(tx *tx) error {
		h, err := s.find(ctx, tx, runnerID, leaseID)
		if err != nil {
			return err
		}
		if !h.live || h.cancelling {
			return ErrLeaseLost
		}
		var raw string
		if err := tx.QueryRowContext(ctx, "SELECT spec FROM tasks WHERE id = ?", h.taskID).Scan(&raw); err != nil {
			return err
		}
		spec, err := s.decodeSpec(h.taskID, raw)
		step = spec.Step
		return err
	})
	return step, err
}

// Finish stores the result of a task and frees its slots. A repeat under the
// same lease changes nothing.
func (s *Store) Finish(ctx context.Context, runnerID string, done *runner.TaskDone) error {
	return s.tx(ctx, func(tx *tx) error {
		h, err := s.find(ctx, tx, runnerID, string(done.LeaseID))
		if err != nil || !h.live {
			return err
		}
		state, reason := events.TaskState(done.Status), ""
		if state == events.TaskStateFailed {
			reason = clip(done.Summary)
		}
		var result *string
		if done.Result != nil {
			raw, err := json.Marshal(done.Result)
			if err != nil {
				return err
			}
			result = new(string(raw))
		}
		limited := false
		if state == events.TaskStateFailed && done.LimitedForMs != nil {
			// More milliseconds than a time.Duration has are more than the longest pause too.
			length := time.Duration(min(*done.LimitedForMs, int(maxPause/time.Millisecond))) * time.Millisecond
			if limited, err = s.pause(ctx, tx, h.taskID, length); err != nil {
				return err
			}
		}
		_, err = update(ctx, tx, "UPDATE tasks SET state = ?, reason = ?, lease_until = NULL, summary = ?, artifacts = ?, result = ?, limited = ? WHERE id = ?",
			string(state), reason, done.Summary, formatList(done.Artifacts), result, limited, h.taskID)
		if err != nil {
			return err
		}
		return s.report(ctx, tx, h.taskID, state, reason)
	})
}

// Expire ends every lease whose time is up. The task goes back to its place in
// the queue, or fails after maxAttempts leases, or ends as cancelled when that
// was asked. It returns the tasks it took.
func (s *Store) Expire(ctx context.Context, maxAttempts int) (taskIDs []string, err error) {
	err = s.tx(ctx, func(tx *tx) error {
		taskIDs = nil
		for {
			var id string
			var attempts int
			var cancelling bool
			err := tx.QueryRowContext(ctx, "SELECT id, attempts, cancelling FROM tasks WHERE "+overdue+" ORDER BY lease_until LIMIT 1", s.clock.Now().UnixMilli()).
				Scan(&id, &attempts, &cancelling)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			state, reason := events.TaskStateQueued, leaseLost(attempts, maxAttempts)
			if cancelling {
				state = events.TaskStateCancelled
			} else if attempts >= maxAttempts {
				state = events.TaskStateFailed
			}
			if err := s.release(ctx, tx, id, state, reason); err != nil {
				return err
			}
			taskIDs = append(taskIDs, id)
		}
	})
	return taskIDs, err
}

// ExtendLeases gives every lease at least until a moment. The Hub calls it when
// it starts: no heartbeat could reach it while it was down.
func (s *Store) ExtendLeases(ctx context.Context, until time.Time) error {
	return s.tx(ctx, func(tx *tx) error {
		_, err := update(ctx, tx, "UPDATE tasks SET lease_until = max(lease_until, ?) WHERE lease_until IS NOT NULL", until.UnixMilli())
		return err
	})
}

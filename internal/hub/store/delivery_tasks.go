package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

// The queries of DeliveryTasks. Each one seeks on the index of (stream, seq), so none reads the
// whole log; a test checks their plans.
const (
	// deliveryTaskEvents lists the delivery.state events that wait for a task, in order.
	deliveryTaskEvents = `SELECT data ->> '$.taskId', coalesce(data ->> '$.round', 0) FROM events
		WHERE stream = ? AND type = 'delivery.state' AND data ->> '$.taskId' IS NOT NULL ORDER BY seq`
	// taskStateEvents lists the task.state events of a task.
	taskStateEvents = `SELECT ts, data ->> '$.state', coalesce(data ->> '$.reason', '') FROM events WHERE stream = ? ORDER BY seq`
	// taskTokens sums the turns of a task. A sum stops at the largest integer that the API allows
	// (2^53-1), so that many valid reports cannot make a response that its clients refuse.
	taskTokens = `SELECT
		count(*) FILTER (WHERE type = 'turn.started'),
		count(*) FILTER (WHERE type = 'turn.finished'),
		min(CAST(total(CASE WHEN type = 'turn.finished' THEN data ->> '$.usage.input' END) AS INTEGER), 9007199254740991),
		min(CAST(total(CASE WHEN type = 'turn.finished' THEN data ->> '$.usage.output' END) AS INTEGER), 9007199254740991),
		min(CAST(total(CASE WHEN type = 'turn.finished' THEN data ->> '$.usage.cacheRead' END) AS INTEGER), 9007199254740991),
		min(CAST(total(CASE WHEN type = 'turn.finished' THEN data ->> '$.usage.cacheWrite' END) AS INTEGER), 9007199254740991),
		min(CAST(total(CASE WHEN type = 'turn.finished' THEN data ->> '$.usage.totalTokens' END) AS INTEGER), 9007199254740991)
		FROM events WHERE stream = ?`
	// taskLastEvent is the newest event of a task.
	taskLastEvent = `SELECT id FROM events WHERE stream = ? ORDER BY seq DESC LIMIT 1`
	// taskRemoved says whether the transcript of a task was removed.
	taskRemoved = `SELECT EXISTS (SELECT 1 FROM removals WHERE stream = ?)`
)

// leaseLost is the reason of a task whose attempt ended without a report.
func leaseLost(attempts, most int) string { return fmt.Sprintf("lease %d of %d lost", attempts, most) }

func isLeaseLost(reason string) bool {
	return strings.HasPrefix(reason, "lease ") && strings.HasSuffix(reason, " lost")
}

// deliveryTasks returns all tasks that a delivery has made, oldest first: those that its own
// delivery.state events wait for. It reads from db, so a transaction gives one moment.
func deliveryTasks(ctx context.Context, db querier, id string) ([]api.DeliveryTaskRun, error) {
	rows, err := db.QueryContext(ctx, deliveryTaskEvents, DeliveryStream(id))
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err reports a failed read
	var ids []string
	rounds := map[string]int{}
	for rows.Next() {
		var task string
		var round int
		if err := rows.Scan(&task, &round); err != nil {
			return nil, err
		}
		if _, seen := rounds[task]; !seen {
			ids = append(ids, task)
			rounds[task] = round
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	out := []api.DeliveryTaskRun{}
	for _, task := range ids {
		run, ok, err := taskRun(ctx, db, task)
		if err != nil {
			return nil, err
		}
		if ok {
			run.Round = rounds[task]
			out = append(out, run)
		}
	}
	return out, nil
}

// taskRun describes one task. ok is false for a task that the Hub does not have.
func taskRun(ctx context.Context, db querier, id string) (run api.DeliveryTaskRun, ok bool, err error) {
	var state, reason, model, step string
	rows, err := db.QueryContext(ctx, `SELECT state, reason, CASE WHEN json_valid(spec) THEN coalesce(spec ->> '$.model', '') ELSE '' END,
		CASE WHEN json_valid(spec) THEN coalesce(spec ->> '$.step.kind', '') ELSE '' END FROM tasks WHERE id = ?`, id)
	if err != nil {
		return run, false, err
	}
	if rows.Next() {
		ok = true
		err = rows.Scan(&state, &reason, &model, &step)
	}
	if err == nil {
		err = rows.Err()
	}
	_ = rows.Close()
	if err != nil || !ok {
		return run, false, err
	}
	run.ID, run.State = events.Ulid(id), events.TaskState(state)
	if reason != "" {
		run.Reason = &reason
	}
	run.Model, run.Step = modelName(model), runner.StepKind(step)

	complete := true
	rows, err = db.QueryContext(ctx, taskStateEvents, stateStream+id)
	if err != nil {
		return run, false, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err reports a failed read
	var ended *time.Time
	for rows.Next() {
		var ts, st, why string
		if err := rows.Scan(&ts, &st, &why); err != nil {
			return run, false, err
		}
		at, err := time.Parse(time.RFC3339Nano, ts)
		if err != nil {
			return run, false, fmt.Errorf("task %s: %w", id, err)
		}
		at = at.UTC()
		if run.CreatedAt.IsZero() {
			run.CreatedAt = at
		}
		switch events.TaskState(st) {
		case events.TaskStateRunning:
			if run.StartedAt == nil {
				run.StartedAt = &at
			}
		case events.TaskStateDone, events.TaskStateFailed, events.TaskStateCancelled:
			ended = &at
		}
		if isLeaseLost(why) {
			complete = false
		}
	}
	if err := rows.Err(); err != nil {
		return run, false, err
	}
	switch run.State {
	case events.TaskStateDone, events.TaskStateFailed, events.TaskStateCancelled:
		run.EndedAt = ended
	}

	var started, finished int
	t := &run.Tokens
	if err := db.QueryRowContext(ctx, taskTokens, taskStream+id).Scan(&started, &finished, &t.Input, &t.Output, &t.CacheRead, &t.CacheWrite, &t.Total); err != nil {
		return run, false, err
	}
	run.TokensComplete = complete && finished > 0 && started <= finished
	var last string
	switch err := db.QueryRowContext(ctx, taskLastEvent, taskStream+id).Scan(&last); {
	case err == nil:
		run.LastEvent = new(events.Ulid(last))
	case !errors.Is(err, sql.ErrNoRows):
		return run, false, err
	}
	var removed bool
	if err := db.QueryRowContext(ctx, taskRemoved, taskStream+id).Scan(&removed); err != nil {
		return run, false, err
	}
	if removed {
		run.TranscriptRemoved = &removed
	}
	return run, true, nil
}

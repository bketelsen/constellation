package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/snapshot"
)

// Snapshot returns the open tasks and the event-log cursor at one consistent
// read. The cursor is the id of the newest event at that read, nil while the
// log is empty. Tasks that have ended are not included.
func (s *Store) Snapshot(ctx context.Context) (snap snapshot.Snapshot, err error) {
	snap.Tasks = []snapshot.Task{}
	tx, err := s.read.BeginTx(ctx, nil)
	if err != nil {
		return snap, err
	}
	defer tx.Rollback() //nolint:errcheck // a read has nothing to undo
	var cursor sql.NullString
	err = tx.QueryRowContext(ctx, "SELECT id FROM events ORDER BY pos DESC LIMIT 1").Scan(&cursor)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return snap, err
	default:
		snap.Cursor = cursor.String
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, owner, project_id, agent_id, state, reason, attempts, summary, artifacts, created_at
		FROM tasks LEFT JOIN queue ON task_id = id WHERE state NOT IN ('done', 'failed', 'cancelled')
		ORDER BY state = 'queued', run_order, ord`)
	if err != nil {
		return snap, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err reports a failed read
	for rows.Next() {
		var t snapshot.Task
		var id, owner, projectID, agentID, state, artifacts string
		var created int64
		if err := rows.Scan(&id, &owner, &projectID, &agentID, &state, &t.Reason, &t.Attempts,
			&t.Summary, &artifacts, &created); err != nil {
			return snap, err
		}
		t.ID = events.Ulid(id)
		t.Owner = project.Name(owner)
		t.Project = project.Name(projectID)
		t.AgentID = agentID
		t.State = events.TaskState(state)
		if t.Artifacts, err = parseList(artifacts); err != nil {
			return snap, err
		}
		if t.Artifacts == nil {
			t.Artifacts = []string{}
		}
		t.CreatedAt = time.UnixMilli(created).UTC()
		snap.Tasks = append(snap.Tasks, t)
	}
	return snap, rows.Err()
}

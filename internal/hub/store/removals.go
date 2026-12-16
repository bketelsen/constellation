package store

import (
	"context"
	"database/sql"
	_ "embed"
	"time"
)

//go:embed removals.sql
var removalsSQL string

// removable is what goes when the transcript of a task is removed: all events of the stream ?1 but
// those with the tokens, and but the last one, so that the stream ends where it did.
const removable = "stream = ?1 AND type NOT IN ('turn.started', 'turn.finished') AND seq < (SELECT max(seq) FROM events WHERE stream = ?1)"

// OldTranscripts returns the tasks that still have a transcript and whose work ended before a
// time, oldest first. The work of a step ends with its delivery.
//
// The order of the log decides, and the times are only those of the Hub's own events: it looks for
// the first one that is not from before that time, and takes what ended before its place. So
// neither the clock of a runner nor one wrong time of the Hub's own makes something old.
func (s *Store) OldTranscripts(ctx context.Context, before time.Time) (taskIDs []string, err error) {
	first := func(kind string) string {
		return "coalesce((SELECT pos FROM events WHERE " + kindExpr + " = '" + kind + "' AND coalesce(unixepoch(ts) >= ?1, 1) ORDER BY pos LIMIT 1), 9223372036854775807)"
	}
	rows, err := s.read.QueryContext(ctx, `WITH recent (pos) AS MATERIALIZED (SELECT min(`+first(stateStream)+`, `+first(deliveryStream)+`))
		SELECT task_id FROM ended_work, recent WHERE end_pos < recent.pos
			AND EXISTS (SELECT 1 FROM events e WHERE e.stream = 'task/' || task_id AND e.type NOT IN ('turn.started', 'turn.finished')
				AND e.seq < (SELECT max(seq) FROM events WHERE stream = 'task/' || task_id))
		ORDER BY end_pos`, before.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err reports a failed read
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		taskIDs = append(taskIDs, id)
	}
	return taskIDs, rows.Err()
}

// RemoveTranscript removes up to limit events of the transcript of a task, the oldest first, and
// returns how many. Fewer than limit say that nothing is left of it. What says so to the readers
// of the log is stored in the same transaction. The database refuses a task whose work goes on.
func (s *Store) RemoveTranscript(ctx context.Context, taskID string, limit int) (n int64, err error) {
	stream := taskStream + taskID
	err = s.tx(ctx, func(tx *tx) error {
		var last sql.NullInt64
		if err := tx.QueryRowContext(ctx, "SELECT max(pos) FROM (SELECT pos FROM events WHERE "+removable+" ORDER BY pos LIMIT ?2)", stream, limit).Scan(&last); err != nil || !last.Valid {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO removals (stream, pos) VALUES (?, ?)", stream, last.Int64); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, "DELETE FROM events WHERE "+removable+" AND pos <= ?2", stream, last.Int64)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// LastRemoval returns the number of the newest removal, 0 before the first.
func (s *Store) LastRemoval(ctx context.Context) (id int64, err error) {
	err = s.read.QueryRowContext(ctx, "SELECT coalesce(max(id), 0) FROM removals").Scan(&id)
	return id, err
}

// RemovedAfter says whether something after a position is gone from the named streams, or from any
// without names, by a removal that is newer than the one that the reader knows. Ask after
// EventsAfter: then a removal before that read is seen.
func (s *Store) RemovedAfter(ctx context.Context, pos int64, streams []string, known int64) (yes bool, err error) {
	where, args := afterWhere(pos, streams)
	err = s.read.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM removals WHERE "+where+" AND id > ?)", append(args, known)...).Scan(&yes)
	return yes, err
}

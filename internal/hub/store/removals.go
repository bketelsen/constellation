package store

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"time"
)

//go:embed removals.sql
var removalsSQL string

// NextDay returns when the next day of the log is due, the zero time before the first one.
func (s *Store) NextDay(ctx context.Context) (due time.Time, err error) {
	var last int64
	err = s.read.QueryRowContext(ctx, "SELECT at FROM days ORDER BY n DESC LIMIT 1").Scan(&last)
	if errors.Is(err, sql.ErrNoRows) {
		return due, nil
	}
	return time.UnixMilli(last).Add(Day), err
}

// Day is the time between two days of the log.
const Day = 24 * time.Hour

// BeginDay notes the end of the log for a new day.
func (s *Store) BeginDay(ctx context.Context) error {
	return s.tx(ctx, func(tx *tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO days (at, pos) SELECT ?, coalesce(max(pos), 0) FROM events", s.clock.Now().UnixMilli())
		return err
	})
}

// ForgetDays begins the count of the days anew.
func (s *Store) ForgetDays(ctx context.Context) error {
	return s.tx(ctx, func(tx *tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM days")
		return err
	})
}

// OldTranscripts returns the tasks that still have a transcript and whose work had ended when
// the day before the last so many days began, oldest first. The work of a step ends with its delivery. It reads
// the time of no event: only the order of the log decides.
func (s *Store) OldTranscripts(ctx context.Context, days int) (taskIDs []string, err error) {
	rows, err := s.read.QueryContext(ctx, `SELECT task_id FROM ended_work
		WHERE end_pos <= (SELECT pos FROM days ORDER BY n DESC LIMIT 1 OFFSET ?1)
			AND EXISTS (SELECT 1 FROM events e WHERE e.stream = 'task/' || task_id AND e.type NOT IN ('turn.started', 'turn.finished')
				AND e.pos > coalesce((SELECT pos FROM removals WHERE stream = 'task/' || task_id), 0)
				AND e.pos < (SELECT max(pos) FROM events WHERE stream = 'task/' || task_id))
		ORDER BY end_pos`, days)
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

// What goes is all of a transcript but the events with the tokens, and but the last event, so that the
// stream ends where it did. Each batch begins after the last one and goes along the index of
// (stream, pos), so that a long transcript takes no longer for each. A test checks it.
const (
	nextRemoval = `SELECT max(pos) FROM (SELECT pos FROM events WHERE stream = ?1 AND pos > ?2 AND pos < (SELECT max(pos) FROM events WHERE stream = ?1)
		AND type NOT IN ('turn.started', 'turn.finished') ORDER BY pos LIMIT ?3)`
	removeUntil = "DELETE FROM events WHERE stream = ?1 AND pos > ?2 AND pos <= ?3 AND type NOT IN ('turn.started', 'turn.finished')"
)

// RemoveTranscript removes up to limit events of the transcript of a task, the oldest first, and
// returns how many. Fewer than limit say that nothing is left of it. What says so to the readers
// of the log is stored in the same transaction. The database refuses a task whose work goes on.
func (s *Store) RemoveTranscript(ctx context.Context, taskID string, limit int) (n int64, err error) {
	stream := taskStream + taskID
	err = s.tx(ctx, func(tx *tx) error {
		var from int64
		if err := tx.QueryRowContext(ctx, "SELECT coalesce(max(pos), 0) FROM removals WHERE stream = ?", stream).Scan(&from); err != nil {
			return err
		}
		var until sql.NullInt64
		if err := tx.QueryRowContext(ctx, nextRemoval, stream, from, limit).Scan(&until); err != nil || !until.Valid {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO removals (stream, pos) VALUES (?, ?)", stream, until.Int64); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, removeUntil, stream, from, until.Int64)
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

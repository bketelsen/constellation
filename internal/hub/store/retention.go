package store

import (
	"context"
	"time"
)

// retentionMigration adds the Hub's receive time to events and lets a retention
// transaction delete a bounded prefix of the log while ordinary SQL still
// cannot delete an event. A delete is allowed only at or below the cutoff that
// PruneEvents sets for the length of its transaction.
const retentionMigration = `
ALTER TABLE events ADD COLUMN received_at INTEGER NOT NULL DEFAULT 0;
DROP TRIGGER events_no_update;
UPDATE events SET received_at = coalesce(CAST(strftime('%s', ts) AS INTEGER) * 1000, 0);
CREATE TRIGGER events_no_update BEFORE UPDATE ON events BEGIN SELECT RAISE(ABORT, 'events is append-only'); END;
DROP TRIGGER events_no_delete;
CREATE TABLE event_retention (
  id     INTEGER PRIMARY KEY CHECK (id = 1),
  cutoff INTEGER NOT NULL DEFAULT -1
) STRICT;
INSERT INTO event_retention (id, cutoff) VALUES (1, -1);
CREATE TRIGGER events_no_delete BEFORE DELETE ON events
WHEN OLD.pos > (SELECT cutoff FROM event_retention WHERE id = 1)
BEGIN SELECT RAISE(ABORT, 'events is append-only'); END;
`

// PruneEvents deletes events received before before (when before is not zero)
// and events older than the newest keep (when keep is greater than zero). A
// zero time and a keep of zero or less leave that limit off. Events of tasks
// that have not ended are kept, because their runners still continue their
// streams. It returns how many events were deleted.
func (s *Store) PruneEvents(ctx context.Context, before time.Time, keep int) (deleted int64, err error) {
	if before.IsZero() && keep <= 0 {
		return 0, nil
	}
	err = s.tx(ctx, func(tx *tx) error {
		var countCutoff, ageCutoff int64
		if keep > 0 {
			if err := tx.QueryRowContext(ctx,
				"SELECT coalesce(max(pos), 0) FROM (SELECT pos FROM events ORDER BY pos DESC LIMIT -1 OFFSET ?)", keep).
				Scan(&countCutoff); err != nil {
				return err
			}
		}
		if !before.IsZero() {
			if err := tx.QueryRowContext(ctx,
				"SELECT coalesce(max(pos), 0) FROM events WHERE received_at <= ?", before.UnixMilli()).
				Scan(&ageCutoff); err != nil {
				return err
			}
		}
		cutoff := max(countCutoff, ageCutoff)
		if cutoff <= 0 {
			return nil
		}
		if _, err := tx.ExecContext(ctx, "UPDATE event_retention SET cutoff = ? WHERE id = 1", cutoff); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `WITH active(stream) AS (
			SELECT 'task/' || id FROM tasks WHERE state NOT IN ('done', 'failed', 'cancelled')
			UNION ALL
			SELECT 'task-state/' || id FROM tasks WHERE state NOT IN ('done', 'failed', 'cancelled')
		)
		DELETE FROM events WHERE pos <= ? AND stream NOT IN (SELECT stream FROM active)`, cutoff)
		if err != nil {
			return err
		}
		if deleted, err = res.RowsAffected(); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "UPDATE event_retention SET cutoff = -1 WHERE id = 1")
		return err
	})
	return deleted, err
}

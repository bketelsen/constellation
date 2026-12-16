-- The removal of old transcripts (ADR-0026).

-- Where the work of each task that has ended ended in the log: the end of the task, and for a step
-- the end of its delivery, whichever came later. Both are events of the Hub. It is NULL while
-- the delivery goes on, and for a task that the Hub cannot read.
CREATE VIEW ended_work (task_id, end_pos) AS
SELECT t.id, CASE
    WHEN NOT json_valid(t.spec) THEN NULL
    WHEN t.spec ->> '$.step' IS NULL THEN (SELECT max(pos) FROM events WHERE stream = 'task-state/' || t.id)
    ELSE max((SELECT max(pos) FROM events WHERE stream = 'task-state/' || t.id),
      (SELECT (SELECT max(pos) FROM events WHERE stream = 'delivery/' || d.id) FROM deliveries d
        WHERE d.id = t.spec ->> '$.step.deliveryId' AND d.waits_for = 'nothing')) END
FROM tasks t WHERE t.state IN ('done', 'failed', 'cancelled');

-- What was removed from the log, one row for each stream. A reader that is before such a place
-- has missed something.
CREATE TABLE removals (
  id     INTEGER PRIMARY KEY AUTOINCREMENT, -- a new one for each removal, also of the same stream
  stream TEXT NOT NULL UNIQUE CHECK (substr(stream, 1, 5) = 'task/'),
  pos    INTEGER NOT NULL -- of the last event of the stream that was removed
) STRICT;
CREATE INDEX removals_pos ON removals (pos);
CREATE TRIGGER removals_ended BEFORE INSERT ON removals
WHEN NOT EXISTS (SELECT 1 FROM ended_work WHERE task_id = substr(NEW.stream, 6) AND end_pos > NEW.pos)
BEGIN SELECT RAISE(ABORT, 'the work of this task has not ended'); END;

-- The log is still append-only, but for what a row in removals says.
DROP TRIGGER events_no_delete;
CREATE TRIGGER events_no_delete BEFORE DELETE ON events
WHEN NOT EXISTS (SELECT 1 FROM removals WHERE stream = OLD.stream AND pos >= OLD.pos)
BEGIN SELECT RAISE(ABORT, 'events is append-only'); END;

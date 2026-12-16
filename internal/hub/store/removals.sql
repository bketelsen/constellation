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

-- The days of the log, while the Hub removes old transcripts. The Hub's timer makes them, one after 24
-- hours, so no wrong time of a clock or of an event can make something old.
CREATE TABLE days (
  n   INTEGER PRIMARY KEY AUTOINCREMENT,
  at  INTEGER NOT NULL, -- only so that a Hub that starts again knows when the next day is
  pos INTEGER NOT NULL -- the end of the log then
) STRICT;

-- What was removed from the log, one row for each stream. A reader that is before such a place
-- has missed something.
CREATE TABLE removals (
  id     INTEGER PRIMARY KEY AUTOINCREMENT, -- a new one for each removal, also of the same stream
  stream TEXT NOT NULL UNIQUE CHECK (substr(stream, 1, 5) = 'task/'),
  pos    INTEGER NOT NULL -- of the last event of the stream that was removed
) STRICT;
CREATE INDEX removals_pos ON removals (pos);
-- It only moves on, and never to the last event of the stream.
CREATE TRIGGER removals_ended BEFORE INSERT ON removals
WHEN NOT EXISTS (SELECT 1 FROM ended_work WHERE task_id = substr(NEW.stream, 6) AND end_pos IS NOT NULL)
  OR NEW.pos >= (SELECT max(pos) FROM events WHERE stream = NEW.stream)
  OR NEW.pos <= (SELECT pos FROM removals WHERE stream = NEW.stream)
BEGIN SELECT RAISE(ABORT, 'the work of this task has not ended, or this is not a place in its transcript'); END;
CREATE TRIGGER removals_no_update BEFORE UPDATE ON removals BEGIN SELECT RAISE(ABORT, 'removals are added, not changed'); END;
CREATE TRIGGER removals_no_delete BEFORE DELETE ON removals BEGIN SELECT RAISE(ABORT, 'removals are kept'); END;

-- The log is still append-only, but for what a row in removals says. The events with the tokens stay.
DROP TRIGGER events_no_delete;
CREATE TRIGGER events_no_delete BEFORE DELETE ON events
WHEN OLD.type IN ('turn.started', 'turn.finished') OR NOT EXISTS (SELECT 1 FROM removals WHERE stream = OLD.stream AND pos >= OLD.pos)
BEGIN SELECT RAISE(ABORT, 'events is append-only'); END;

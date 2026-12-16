-- The conversation with the chief (ADR-0030).

-- The owner says at the registration which runners may run the chief, because a turn has text of
-- every project.
ALTER TABLE runners ADD COLUMN chief INTEGER NOT NULL DEFAULT 0;

-- One row for each question with its answer. It is not in the event log, so that it can go.
CREATE TABLE chief_turns (
  ord        INTEGER PRIMARY KEY AUTOINCREMENT,
  id         TEXT NOT NULL UNIQUE, -- made by the page, so that the same question is asked once
  at         INTEGER NOT NULL, -- of the question
  browser    TEXT NOT NULL,
  question   TEXT NOT NULL,
  fresh      INTEGER NOT NULL, -- the chief does not get what was said before
  state      TEXT NOT NULL CHECK (state IN ('waiting', 'running', 'done', 'failed', 'stopped')),
  reason     TEXT NOT NULL DEFAULT '',
  answer     TEXT NOT NULL DEFAULT '', -- or as much of it as there is
  model      TEXT NOT NULL DEFAULT '',
  runner_id  TEXT NOT NULL DEFAULT '',
  run_id     TEXT NOT NULL DEFAULT '', -- of the newest time that it was given to a runner
  runs       INTEGER NOT NULL DEFAULT 0,
  until      INTEGER NOT NULL DEFAULT 0, -- the wait for a runner, or for its next word, ends then
  run_until  INTEGER NOT NULL DEFAULT 0, -- the run ends then, whatever it says
  retry_at   INTEGER NOT NULL DEFAULT 0, -- when the plan can be tried again
  first_at   INTEGER NOT NULL DEFAULT 0, -- of the first words
  ended_at   INTEGER NOT NULL DEFAULT 0,
  input      INTEGER NOT NULL DEFAULT 0,
  output     INTEGER NOT NULL DEFAULT 0,
  cache_read INTEGER NOT NULL DEFAULT 0,
  cache_write INTEGER NOT NULL DEFAULT 0,
  days       INTEGER NOT NULL DEFAULT 0 -- that have begun since; the first can begin at once
) STRICT;
CREATE UNIQUE INDEX chief_turns_open ON chief_turns (state IN ('waiting', 'running')) WHERE state IN ('waiting', 'running');
CREATE TRIGGER chief_turns_kept BEFORE DELETE ON chief_turns WHEN OLD.days <= 90
BEGIN SELECT RAISE(ABORT, 'a turn of the chief is kept for 90 days'); END;

-- When the Hub counted the last day. At most one row.
CREATE TABLE chief_day (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  at INTEGER NOT NULL
) STRICT;

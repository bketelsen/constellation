-- Every time is in Unix milliseconds, except events.ts, which is the event's own.

-- The event log, the source of truth. Nothing updates or deletes a row.
CREATE TABLE events (
  pos    INTEGER PRIMARY KEY AUTOINCREMENT, -- order of the whole log, the SSE cursor
  id     TEXT NOT NULL UNIQUE,
  stream TEXT NOT NULL,
  seq    INTEGER NOT NULL,
  ts     TEXT NOT NULL,
  type   TEXT NOT NULL,
  data   TEXT NOT NULL,
  UNIQUE (stream, seq)
) STRICT;
CREATE TRIGGER events_no_update BEFORE UPDATE ON events BEGIN SELECT RAISE(ABORT, 'events is append-only'); END;
CREATE TRIGGER events_no_delete BEFORE DELETE ON events BEGIN SELECT RAISE(ABORT, 'events is append-only'); END;

CREATE TABLE tokens (
  id         TEXT PRIMARY KEY,
  kind       TEXT NOT NULL CHECK (kind IN ('client', 'runner')),
  name       TEXT NOT NULL,
  hash       BLOB NOT NULL, -- SHA-256; the token itself is never stored
  created_at INTEGER NOT NULL,
  revoked_at INTEGER
) STRICT;
CREATE UNIQUE INDEX tokens_name ON tokens (kind, name) WHERE revoked_at IS NULL;

-- A runner has the id of its token. The first block is trust, set at
-- registration; the second is what the runner said in its last hello.
CREATE TABLE runners (
  id             TEXT PRIMARY KEY REFERENCES tokens (id),
  isolation      TEXT NOT NULL CHECK (isolation IN ('sandbox', 'host')),
  allow_owners   TEXT NOT NULL, -- JSON list, empty = every owner
  allow_projects TEXT NOT NULL, -- JSON list, empty = every project
  max_slots      INTEGER NOT NULL, -- the Hub's own limit, 0 = hello.slots

  facts     TEXT,
  labels    TEXT,
  slots     INTEGER,
  version   TEXT,
  last_seen INTEGER
) STRICT;

CREATE TABLE tasks (
  ord             INTEGER PRIMARY KEY AUTOINCREMENT, -- first in, first out
  id              TEXT NOT NULL UNIQUE,
  project_id      TEXT NOT NULL,
  project_version INTEGER NOT NULL,
  project_slots   INTEGER NOT NULL, -- from the pinned spec, 0 = the Hub's default
  owner           TEXT NOT NULL,
  agent_id        TEXT NOT NULL,
  provider        TEXT NOT NULL, -- of the model, empty for the scripted one
  spec            TEXT NOT NULL, -- TaskSpec of runner.schema.json: the pinned plan
  priority        INTEGER NOT NULL, -- lower runs first
  state           TEXT NOT NULL CHECK (state IN ('queued', 'leased', 'running', 'gated', 'done', 'failed', 'cancelled')),
  reason          TEXT NOT NULL DEFAULT '',
  attempts        INTEGER NOT NULL DEFAULT 0,
  cancelling      INTEGER NOT NULL DEFAULT 0,
  runner_id       TEXT REFERENCES runners (id),
  lease_id        TEXT UNIQUE, -- kept after task.done, so a repeated task.done is recognised
  lease_until     INTEGER, -- set exactly while the task holds a slot
  summary         TEXT NOT NULL DEFAULT '',
  artifacts       TEXT NOT NULL DEFAULT '[]',
  created_at      INTEGER NOT NULL,
  CHECK ((lease_until IS NOT NULL) = (state IN ('leased', 'running', 'gated')))
) STRICT;
CREATE INDEX tasks_queue ON tasks (priority, ord) WHERE state = 'queued';
CREATE INDEX tasks_leased ON tasks (lease_until) WHERE lease_until IS NOT NULL;

-- Task starts per model provider in the last minute, for its rate limit.
CREATE TABLE provider_starts (
  lease_id TEXT PRIMARY KEY,
  provider TEXT NOT NULL,
  at       INTEGER NOT NULL
) STRICT;

-- The changes that a page asked for with an id of its own, so that it can ask again when it lost
-- the answer (ADR-0022). Only those that were made are here. Old ones are removed.
CREATE TABLE changes (
  id          TEXT PRIMARY KEY, -- a ULID that the page made
  request     TEXT NOT NULL,    -- what was asked for, so that an id stands for one thing only
  delivery_id TEXT NOT NULL,
  at          INTEGER NOT NULL
) STRICT;
CREATE INDEX changes_at ON changes (at);

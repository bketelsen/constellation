-- Each order of the work that the chief made (ADR-0030), at most one for a turn. It goes with its turn.
CREATE TABLE chief_orders (
  turn_id   TEXT PRIMARY KEY REFERENCES chief_turns (id) ON DELETE CASCADE,
  at        INTEGER NOT NULL,
  moves     TEXT NOT NULL, -- JSON: each delivery that came first, in order, with its place before and after
  undone_at INTEGER NOT NULL DEFAULT 0,
  undone_by TEXT NOT NULL DEFAULT '', -- the browser
  over      INTEGER NOT NULL DEFAULT 0 -- 1: somebody has changed the order since, so the old one stays away
) STRICT;

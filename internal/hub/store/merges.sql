-- What the Hub may merge by itself, and what it did about it (ADR-0025).

-- The rules of the owner. Without one for a repository and a branch, the Hub merges nothing there.
-- A change ends the old rule and makes a new one, so the history stays.
CREATE TABLE merge_rules (
  ord      INTEGER PRIMARY KEY AUTOINCREMENT,
  repo     TEXT NOT NULL CHECK (repo <> ''), -- owner/name on GitHub
  base     TEXT NOT NULL CHECK (base <> ''), -- the branch that it merges into
  up_to    TEXT NOT NULL CHECK (up_to IN ('L3', 'L4', '')), -- the strictest risk level that it merges; '' when it was turned off while it was off
  browser  TEXT NOT NULL CHECK (browser <> ''), -- the paired browser that turned it on
  at       INTEGER NOT NULL,
  ended_by TEXT, -- the paired browser that ended it
  ended_at INTEGER,
  CHECK ((ended_by IS NULL) = (ended_at IS NULL)),
  CHECK (up_to <> '' OR ended_at IS NOT NULL)
) STRICT;
CREATE UNIQUE INDEX merge_rules_now ON merge_rules (repo COLLATE NOCASE, base) WHERE ended_at IS NULL;
CREATE TRIGGER merge_rules_kept BEFORE DELETE ON merge_rules BEGIN SELECT RAISE(ABORT, 'merge rules are kept'); END;
CREATE TRIGGER merge_rules_fixed BEFORE UPDATE ON merge_rules
WHEN OLD.ended_at IS NOT NULL OR NEW.repo <> OLD.repo OR NEW.base <> OLD.base OR NEW.up_to <> OLD.up_to OR NEW.browser <> OLD.browser OR NEW.at <> OLD.at
BEGIN SELECT RAISE(ABORT, 'a merge rule only ends'); END;

-- A rule takes up each commit of a delivery at most once.
CREATE TABLE merge_tries (
  delivery_id TEXT NOT NULL REFERENCES deliveries (id),
  head        TEXT NOT NULL,
  rule        INTEGER NOT NULL REFERENCES merge_rules (ord),
  at          INTEGER NOT NULL,
  asked_at    INTEGER, -- when GitHub was first asked to merge it, stored before the request
  refused     TEXT NOT NULL DEFAULT '', -- why it is the owner's to merge after all
  PRIMARY KEY (delivery_id, head)
) STRICT;
CREATE TRIGGER merge_tries_kept BEFORE DELETE ON merge_tries BEGIN SELECT RAISE(ABORT, 'merge tries are kept'); END;

-- Set once somebody has sent a note to its agents with a client token, which can be that of an agent.
-- Nobody knows that of a delivery that a Hub before this version made, so it counts as set.
ALTER TABLE deliveries ADD COLUMN steered INTEGER NOT NULL DEFAULT 1 CHECK (steered IN (0, 1));

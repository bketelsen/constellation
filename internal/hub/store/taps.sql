-- What the chief may only ask for, and what the owner decided (ADR-0035). A row with no outcome waits.
CREATE TABLE taps (
  id          TEXT PRIMARY KEY,
  kind        TEXT NOT NULL CHECK (kind IN ('merge', 'rule')),
  repo        TEXT NOT NULL CHECK (repo <> ''), -- owner/name on GitHub
  base        TEXT NOT NULL CHECK (base <> ''), -- the branch
  pull        INTEGER,       -- of a merge: the pull request, its title then, and the only commit that gets merged
  title       TEXT NOT NULL,
  head        TEXT,
  up_to       TEXT CHECK (up_to IN ('L3', 'L4', '')), -- of a rule: '' turns it off
  seen        INTEGER,       -- and how often the rule of this branch had changed
  author      TEXT NOT NULL, -- name of the token that asked
  created_at  INTEGER NOT NULL,
  outcome     TEXT CHECK (outcome IN ('done', 'rejected')),
  decided_by  TEXT,          -- name of the browser
  decided_at  INTEGER,
  change_id   TEXT,          -- of the decision, so that the page can ask again
  CHECK ((outcome IS NULL) = (decided_by IS NULL) AND (outcome IS NULL) = (decided_at IS NULL) AND (outcome IS NULL) = (change_id IS NULL)),
  CHECK (CASE kind WHEN 'merge' THEN pull IS NOT NULL AND head IS NOT NULL AND up_to IS NULL AND seen IS NULL ELSE pull IS NULL AND head IS NULL AND up_to IS NOT NULL AND seen IS NOT NULL END)
) STRICT;
-- The next one for the same thing replaces the one that still waits.
CREATE UNIQUE INDEX taps_waiting ON taps (kind, repo COLLATE NOCASE, CASE kind WHEN 'merge' THEN '' ELSE base END, coalesce(pull, 0)) WHERE outcome IS NULL;
-- What the owner has read is what happens.
CREATE TRIGGER taps_stay BEFORE UPDATE OF id, kind, repo, base, pull, title, head, up_to, seen, author, created_at ON taps BEGIN SELECT RAISE(ABORT, 'what was asked for never changes'); END;
CREATE TRIGGER taps_decided_once BEFORE UPDATE ON taps WHEN OLD.outcome IS NOT NULL BEGIN SELECT RAISE(ABORT, 'it is decided once'); END;
CREATE TRIGGER taps_kept BEFORE DELETE ON taps WHEN OLD.outcome IS NOT NULL BEGIN SELECT RAISE(ABORT, 'a decision is kept'); END;

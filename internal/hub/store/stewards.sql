-- A steward looks after a group of projects (ADR-0037). Its kind is that of all its repositories at GitHub, and never changes.
CREATE TABLE stewards (
  name       TEXT PRIMARY KEY,
  private    INTEGER NOT NULL CHECK (private IN (0, 1)),
  author     TEXT NOT NULL, -- name of the browser or the token
  created_at INTEGER NOT NULL
) STRICT;
CREATE TRIGGER stewards_no_update BEFORE UPDATE ON stewards BEGIN SELECT RAISE(ABORT, 'a steward keeps its name and its kind'); END;
CREATE TRIGGER stewards_no_delete BEFORE DELETE ON stewards BEGIN SELECT RAISE(ABORT, 'stewards are kept'); END;

-- A project has at most one.
CREATE TABLE steward_projects (
  project_id TEXT PRIMARY KEY REFERENCES projects (id),
  steward    TEXT NOT NULL REFERENCES stewards (name)
) STRICT;

-- Every version of each notebook, the newest one counts. Only a paired browser writes one.
CREATE TABLE notebooks (
  steward TEXT NOT NULL REFERENCES stewards (name),
  version INTEGER NOT NULL CHECK (version > 0),
  text    TEXT NOT NULL,
  browser TEXT NOT NULL CHECK (browser <> ''),
  at      INTEGER NOT NULL,
  PRIMARY KEY (steward, version)
) STRICT;
CREATE TRIGGER notebooks_no_update BEFORE UPDATE ON notebooks BEGIN SELECT RAISE(ABORT, 'notebooks is append-only'); END;
CREATE TRIGGER notebooks_no_delete BEFORE DELETE ON notebooks BEGIN SELECT RAISE(ABORT, 'notebooks is append-only'); END;

-- The chief can also ask for another text of a notebook. SQLite cannot change a CHECK, so the table is made anew, with what it has.
CREATE TABLE taps_new (
  id          TEXT PRIMARY KEY,
  kind        TEXT NOT NULL CHECK (kind IN ('merge', 'rule', 'notebook')),
  repo        TEXT NOT NULL, -- owner/name on GitHub, '' of a notebook
  base        TEXT NOT NULL, -- the branch, '' of a notebook
  pull        INTEGER,       -- of a merge: the pull request, its title then, and the only commit that gets merged
  title       TEXT NOT NULL,
  head        TEXT,
  up_to       TEXT CHECK (up_to IN ('L3', 'L4', '')), -- of a rule: '' turns it off
  seen        INTEGER,       -- and how often the rule of this branch had changed. Of a notebook: the version that the new text is made from
  steward     TEXT REFERENCES stewards (name), -- of a notebook: whose it is, and the whole new text
  text        TEXT,
  author      TEXT NOT NULL, -- name of the token that asked
  created_at  INTEGER NOT NULL,
  outcome     TEXT CHECK (outcome IN ('done', 'rejected')),
  decided_by  TEXT,          -- name of the browser
  decided_at  INTEGER,
  change_id   TEXT,          -- of the decision, so that the page can ask again
  CHECK ((outcome IS NULL) = (decided_by IS NULL) AND (outcome IS NULL) = (decided_at IS NULL) AND (outcome IS NULL) = (change_id IS NULL)),
  CHECK (CASE kind
    WHEN 'merge' THEN pull IS NOT NULL AND head IS NOT NULL AND up_to IS NULL AND seen IS NULL
    WHEN 'rule' THEN pull IS NULL AND head IS NULL AND up_to IS NOT NULL AND seen IS NOT NULL
    ELSE pull IS NULL AND head IS NULL AND up_to IS NULL AND seen IS NOT NULL END),
  CHECK ((kind = 'notebook') = (repo = '') AND (kind = 'notebook') = (base = '') AND (kind = 'notebook') = (steward IS NOT NULL) AND (kind = 'notebook') = (text IS NOT NULL))
) STRICT;
INSERT INTO taps_new (id, kind, repo, base, pull, title, head, up_to, seen, author, created_at, outcome, decided_by, decided_at, change_id)
  SELECT id, kind, repo, base, pull, title, head, up_to, seen, author, created_at, outcome, decided_by, decided_at, change_id FROM taps;
DROP TABLE taps;
ALTER TABLE taps_new RENAME TO taps;
-- As in taps.sql.
CREATE UNIQUE INDEX taps_waiting ON taps (kind, repo COLLATE NOCASE, CASE kind WHEN 'merge' THEN '' ELSE base END, coalesce(pull, 0), coalesce(steward, '')) WHERE outcome IS NULL;
CREATE TRIGGER taps_stay BEFORE UPDATE OF id, kind, repo, base, pull, title, head, up_to, seen, steward, text, author, created_at ON taps BEGIN SELECT RAISE(ABORT, 'what was asked for never changes'); END;
CREATE TRIGGER taps_decided_once BEFORE UPDATE ON taps WHEN OLD.outcome IS NOT NULL BEGIN SELECT RAISE(ABORT, 'it is decided once'); END;
CREATE TRIGGER taps_kept BEFORE DELETE ON taps WHEN OLD.outcome IS NOT NULL BEGIN SELECT RAISE(ABORT, 'a decision is kept'); END;

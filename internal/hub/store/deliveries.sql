-- The deliveries: each takes one approved issue to a pull request (ADR-0018).
CREATE TABLE deliveries (
  ord         INTEGER PRIMARY KEY AUTOINCREMENT,
  id          TEXT NOT NULL UNIQUE,
  rev         INTEGER NOT NULL, -- grows with each change: a writer that read an older one is refused

  -- What the owner approved. It never changes.
  project_id  TEXT NOT NULL REFERENCES projects (id),
  repo        TEXT NOT NULL, -- owner/name on GitHub
  base        TEXT NOT NULL, -- the branch that the change goes to
  issue       INTEGER NOT NULL CHECK (issue > 0),
  issue_title TEXT NOT NULL,
  issue_body  TEXT NOT NULL,
  approved_by TEXT NOT NULL,
  created_at  INTEGER NOT NULL,

  state       TEXT NOT NULL CHECK (state IN ('admitted', 'planning', 'coding', 'checking', 'verifying', 'ready', 'needs_owner', 'merged', 'closed', 'cancelled')),
  -- The one next step. An open delivery with none, or with two, cannot be stored.
  waits_for   TEXT NOT NULL,
  task_id     TEXT UNIQUE REFERENCES tasks (id),
  until       INTEGER,
  reason      TEXT NOT NULL, -- what it waits for, in words
  resume      TEXT NOT NULL CHECK (resume IN ('', 'planning', 'coding', 'checking', 'verifying')), -- where a retry goes on

  round       INTEGER NOT NULL DEFAULT 0, -- coding rounds since the owner last approved or retried it
  tries       INTEGER NOT NULL DEFAULT 0, -- tasks of the current step that ended without a result
  level       TEXT NOT NULL DEFAULT '' CHECK (level IN ('', 'L1', 'L2', 'L3', 'L4')),
  plan        TEXT NOT NULL DEFAULT '',
  findings    TEXT NOT NULL DEFAULT '[]' CHECK (json_type(findings) = 'array'), -- for the next coding round
  head        TEXT NOT NULL DEFAULT '', -- the commit that the results below are about
  pull_title  TEXT NOT NULL DEFAULT '',
  pull_body   TEXT NOT NULL DEFAULT '',
  pull        INTEGER, -- the pull request's number, once it has one
  coders      TEXT NOT NULL DEFAULT '[]', -- vendors that may have written the head: none of them reviews it
  trying      TEXT NOT NULL DEFAULT '[]', -- vendors that may still have pushed a commit that nobody reported
  labelled    INTEGER NOT NULL DEFAULT 0 CHECK (labelled IN (0, 1)), -- the pull request may have the ready-for-human label

  CHECK (CASE waits_for
    WHEN 'task'    THEN task_id IS NOT NULL AND until IS NOT NULL AND state IN ('planning', 'coding', 'verifying')
    WHEN 'event'   THEN task_id IS NULL AND until IS NOT NULL AND state IN ('admitted', 'checking', 'verifying')
    WHEN 'owner'   THEN task_id IS NULL AND until IS NULL AND state IN ('ready', 'needs_owner')
    WHEN 'nothing' THEN task_id IS NULL AND until IS NULL AND state IN ('merged', 'closed', 'cancelled')
    ELSE 0 END),
  CHECK (waits_for = 'nothing' OR reason <> ''),
  CHECK ((resume <> '') = (state IN ('ready', 'needs_owner')))
) STRICT;
CREATE UNIQUE INDEX deliveries_issue ON deliveries (repo COLLATE NOCASE, issue) WHERE waits_for <> 'nothing';
CREATE TRIGGER deliveries_approved BEFORE UPDATE OF id, project_id, repo, base, issue, issue_title, issue_body, approved_by, created_at ON deliveries
BEGIN SELECT RAISE(ABORT, 'what the owner approved does not change'); END;
CREATE TRIGGER deliveries_no_delete BEFORE DELETE ON deliveries BEGIN SELECT RAISE(ABORT, 'deliveries are kept'); END;

-- Each act of approval that was seen, such as one setting of a label. It starts a
-- delivery at most once, also when it is seen again after that delivery ended.
CREATE TABLE delivery_approvals (
  approval    TEXT PRIMARY KEY,
  delivery_id TEXT NOT NULL REFERENCES deliveries (id)
) STRICT;

-- The evidence: what each step and check said about a commit. Nothing updates or deletes a row.
CREATE TABLE delivery_results (
  ord         INTEGER PRIMARY KEY AUTOINCREMENT,
  delivery_id TEXT NOT NULL REFERENCES deliveries (id),
  kind        TEXT NOT NULL CHECK (kind IN ('plan', 'code', 'checks', 'review', 'accept', 'ci', 'pushed')),
  head        TEXT NOT NULL, -- empty for a plan
  verdict     TEXT NOT NULL CHECK (verdict IN ('pass', 'changes')),
  findings    TEXT NOT NULL CHECK (json_type(findings) = 'array'),
  task_id     TEXT REFERENCES tasks (id), -- NULL for what the Hub or GitHub said
  model       TEXT NOT NULL DEFAULT '',
  coders      TEXT NOT NULL DEFAULT '[]', -- for a new commit: the coders of the delivery then
  at          INTEGER NOT NULL
) STRICT;
CREATE INDEX delivery_results_of ON delivery_results (delivery_id, ord);
CREATE TRIGGER delivery_results_no_update BEFORE UPDATE ON delivery_results BEGIN SELECT RAISE(ABORT, 'delivery_results is append-only'); END;
CREATE TRIGGER delivery_results_no_delete BEFORE DELETE ON delivery_results BEGIN SELECT RAISE(ABORT, 'delivery_results is append-only'); END;

-- What a step of a delivery ended with: StepResult of runner.schema.json.
ALTER TABLE tasks ADD COLUMN result TEXT;

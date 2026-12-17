-- An issue that the owner refines with an agent (ADR-0034), and what both have said.
CREATE TABLE refinements (
  ord        INTEGER PRIMARY KEY,
  id         TEXT NOT NULL UNIQUE,
  project_id TEXT NOT NULL,
  repo       TEXT NOT NULL,
  base       TEXT NOT NULL,    -- the branch that the agent reads
  issue      INTEGER NOT NULL,
  title      TEXT NOT NULL,    -- these five are the issue as the owner saw it
  body       TEXT NOT NULL,
  author     TEXT NOT NULL,
  digest     TEXT NOT NULL,
  keeps      TEXT NOT NULL,    -- what stays below the new text: the words of somebody else
  browser    TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  state      TEXT NOT NULL CHECK (state IN ('open', 'updated', 'ended')),
  new_title  TEXT NOT NULL DEFAULT '', -- with updated: what the issue got, with keeps. With open: what an update was about to write
  new_body   TEXT NOT NULL DEFAULT ''
) STRICT;
CREATE UNIQUE INDEX refinements_open ON refinements (repo COLLATE NOCASE, issue) WHERE state = 'open';
CREATE INDEX refinements_issue ON refinements (repo COLLATE NOCASE, issue);

CREATE TABLE refinement_rounds (
  refinement_id TEXT NOT NULL REFERENCES refinements (id),
  n             INTEGER NOT NULL, -- from 1
  note          TEXT NOT NULL,    -- the words of the owner
  task_id       TEXT NOT NULL UNIQUE REFERENCES tasks (id),
  at            INTEGER NOT NULL,
  PRIMARY KEY (refinement_id, n)
) STRICT;

-- As in removals.sql. The step of a refinement has no delivery, so its work ends with the task.
DROP VIEW ended_work;
CREATE VIEW ended_work (task_id, end_pos) AS
SELECT t.id, CASE
    WHEN NOT json_valid(t.spec) THEN NULL
    WHEN t.spec ->> '$.step' IS NULL OR t.spec ->> '$.step.kind' = 'refine' THEN (SELECT max(pos) FROM events WHERE stream = 'task-state/' || t.id)
    ELSE max((SELECT max(pos) FROM events WHERE stream = 'task-state/' || t.id),
      (SELECT (SELECT max(pos) FROM events WHERE stream = 'delivery/' || d.id) FROM deliveries d
        WHERE d.id = t.spec ->> '$.step.deliveryId' AND d.waits_for = 'nothing')) END
FROM tasks t WHERE t.state IN ('done', 'failed', 'cancelled');

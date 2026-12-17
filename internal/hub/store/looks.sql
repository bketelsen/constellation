-- Each look of a steward at one repository (ADR-0037). One for each project is made at once, and they run one after the other.
CREATE TABLE looks (
  ord        INTEGER PRIMARY KEY,
  id         TEXT NOT NULL UNIQUE,
  steward    TEXT NOT NULL REFERENCES stewards (name),
  project_id TEXT NOT NULL REFERENCES projects (id),
  author     TEXT NOT NULL,             -- name of the token that asked
  at         INTEGER NOT NULL,
  state      TEXT NOT NULL CHECK (state IN ('waiting', 'working', 'done', 'failed', 'dropped')),
  why        TEXT NOT NULL DEFAULT '',  -- of failed and dropped
  repo       TEXT NOT NULL DEFAULT '',  -- from its first task on: the repository that it reads
  issues     TEXT NOT NULL DEFAULT '{}' CHECK (json_type(issues) = 'object'), -- the open ones that it was told of, with their titles
  head       TEXT NOT NULL DEFAULT '',  -- of done: the commit that it has read
  ended_at   INTEGER,
  CHECK ((state IN ('waiting', 'working')) = (ended_at IS NULL)),
  CHECK (state <> 'working' OR repo <> '')
) STRICT;
CREATE INDEX looks_steward ON looks (steward, ord);
CREATE UNIQUE INDEX looks_working ON looks (steward) WHERE state = 'working';
CREATE UNIQUE INDEX looks_open ON looks (project_id) WHERE ended_at IS NULL;

CREATE TABLE look_tasks (
  look_id TEXT NOT NULL REFERENCES looks (id),
  n       INTEGER NOT NULL, -- from 1
  task_id TEXT NOT NULL UNIQUE REFERENCES tasks (id),
  PRIMARY KEY (look_id, n)
) STRICT;

-- What the looks have brought. An idea has either a text of its own or an open issue.
CREATE TABLE ideas (
  ord         INTEGER PRIMARY KEY,
  id          TEXT NOT NULL UNIQUE,
  steward     TEXT NOT NULL REFERENCES stewards (name),
  project_id  TEXT NOT NULL REFERENCES projects (id),
  repo        TEXT NOT NULL,
  look_id     TEXT NOT NULL REFERENCES looks (id),
  title       TEXT NOT NULL CHECK (title <> ''),
  body        TEXT,
  issue       INTEGER,
  why         TEXT NOT NULL,
  evidence    TEXT NOT NULL CHECK (json_type(evidence) = 'array'),
  benefit     TEXT NOT NULL CHECK (benefit IN ('high', 'medium', 'low')),
  size        TEXT NOT NULL CHECK (size IN ('S', 'M', 'L')),
  weakness    INTEGER NOT NULL CHECK (weakness IN (0, 1)), -- it names one, so it becomes no issue of a public repository
  at          INTEGER NOT NULL,
  state       TEXT NOT NULL DEFAULT 'open' CHECK (state IN ('open', 'picked', 'parked', 'declined', 'gone')),
  reason      TEXT NOT NULL DEFAULT '',
  changed_at  INTEGER,
  changed_by  TEXT NOT NULL DEFAULT '', -- name of the token, '' for the Hub itself
  delivery_id TEXT REFERENCES deliveries (id),
  CHECK ((body IS NULL) = (issue IS NOT NULL)),
  CHECK ((state = 'picked') = (delivery_id IS NOT NULL))
) STRICT;
CREATE INDEX ideas_state ON ideas (state, steward);
CREATE INDEX ideas_repo ON ideas (repo COLLATE NOCASE);
CREATE TRIGGER ideas_no_delete BEFORE DELETE ON ideas BEGIN SELECT RAISE(ABORT, 'ideas are kept'); END;

-- What the looks suggest for a notebook. Only a paired browser puts a line there.
CREATE TABLE suggested_lines (
  ord        INTEGER PRIMARY KEY,
  id         TEXT NOT NULL UNIQUE,
  steward    TEXT NOT NULL REFERENCES stewards (name),
  look_id    TEXT NOT NULL REFERENCES looks (id),
  text       TEXT NOT NULL CHECK (text <> ''),
  at         INTEGER NOT NULL,
  added      INTEGER CHECK (added IN (0, 1)), -- NULL while it waits
  browser    TEXT,
  decided_at INTEGER,
  CHECK ((added IS NULL) = (browser IS NULL) AND (added IS NULL) = (decided_at IS NULL))
) STRICT;
CREATE TRIGGER suggested_lines_stay BEFORE UPDATE OF id, steward, look_id, text, at ON suggested_lines BEGIN SELECT RAISE(ABORT, 'what was suggested never changes'); END;

-- Which deliveries a project had when it left a steward. Their agents could read its notebook, so a steward of the other kind learns nothing of them.
CREATE TABLE steward_left (
  project_id TEXT NOT NULL REFERENCES projects (id),
  steward    TEXT NOT NULL REFERENCES stewards (name),
  last       INTEGER NOT NULL -- ord of the newest delivery then
) STRICT;
CREATE INDEX steward_left_project ON steward_left (project_id);
CREATE TRIGGER steward_projects_left AFTER DELETE ON steward_projects BEGIN
  INSERT INTO steward_left SELECT OLD.project_id, OLD.steward, coalesce((SELECT max(ord) FROM deliveries), 0);
END;

-- As in refinements.sql. A look has no delivery either.
DROP VIEW ended_work;
CREATE VIEW ended_work (task_id, end_pos) AS
SELECT t.id, CASE
    WHEN NOT json_valid(t.spec) THEN NULL
    WHEN t.spec ->> '$.step' IS NULL OR t.spec ->> '$.step.kind' IN ('refine', 'look') THEN (SELECT max(pos) FROM events WHERE stream = 'task-state/' || t.id)
    ELSE max((SELECT max(pos) FROM events WHERE stream = 'task-state/' || t.id),
      (SELECT (SELECT max(pos) FROM events WHERE stream = 'delivery/' || d.id) FROM deliveries d
        WHERE d.id = t.spec ->> '$.step.deliveryId' AND d.waits_for = 'nothing')) END
FROM tasks t WHERE t.state IN ('done', 'failed', 'cancelled');

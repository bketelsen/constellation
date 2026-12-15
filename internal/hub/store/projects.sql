-- The project registry (design section 10.1). A project points at its current
-- version. Its id is the name, unique on the Hub, and its owner never changes.
CREATE TABLE projects (
  id         TEXT PRIMARY KEY,
  owner      TEXT NOT NULL,
  version    INTEGER NOT NULL,
  created_at INTEGER NOT NULL
) STRICT;

-- Every version that was ever saved. Nothing updates or deletes a row.
CREATE TABLE project_versions (
  project_id TEXT NOT NULL REFERENCES projects (id),
  version    INTEGER NOT NULL CHECK (version > 0),
  spec       TEXT NOT NULL, -- ProjectSpec of project.schema.json, with its defaults filled in
  author     TEXT NOT NULL, -- name of the client token that saved it
  reason     TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  PRIMARY KEY (project_id, version)
) STRICT;
CREATE TRIGGER project_versions_no_update BEFORE UPDATE ON project_versions BEGIN SELECT RAISE(ABORT, 'project_versions is append-only'); END;
CREATE TRIGGER project_versions_no_delete BEFORE DELETE ON project_versions BEGIN SELECT RAISE(ABORT, 'project_versions is append-only'); END;

-- Until its first lease a task is not pinned: it follows its project's current
-- version. A task from before this table has no project to follow.
ALTER TABLE tasks ADD COLUMN pinned INTEGER NOT NULL DEFAULT 1;
-- What the task reserves on its runner, from the same spec. Tasks from before
-- these columns may still run, so theirs come from the specs that they have.
-- Nothing may stop this, or the Hub cannot open its database: what is not a whole
-- number from 1 to 2^53-1, the range of the schemas, reserves nothing. The Hub
-- fails a task with an unreadable spec later.
ALTER TABLE tasks ADD COLUMN memory_mib INTEGER NOT NULL DEFAULT 0;
ALTER TABLE tasks ADD COLUMN cpus INTEGER NOT NULL DEFAULT 0;
UPDATE tasks SET
  memory_mib = CASE WHEN json_type(spec, '$.project.runner.resources.memoryMiB') = 'integer' AND json_extract(spec, '$.project.runner.resources.memoryMiB') BETWEEN 1 AND 9007199254740991
    THEN json_extract(spec, '$.project.runner.resources.memoryMiB') ELSE 0 END,
  cpus = CASE WHEN json_type(spec, '$.project.runner.resources.cpus') = 'integer' AND json_extract(spec, '$.project.runner.resources.cpus') BETWEEN 1 AND 9007199254740991
    THEN json_extract(spec, '$.project.runner.resources.cpus') ELSE 0 END
WHERE json_valid(spec);
CREATE INDEX tasks_unpinned ON tasks (project_id) WHERE pinned = 0;

-- The changes that weaken a project, and what the owner decided (ADR-0031). A row with no outcome
-- waits, as long as base_version is the project's current version.
CREATE TABLE project_proposals (
  id           TEXT PRIMARY KEY,
  project_id   TEXT NOT NULL,    -- no reference: a new project does not exist yet
  base_version INTEGER NOT NULL CHECK (base_version >= 0), -- 0 for a new project
  spec         TEXT NOT NULL,    -- as in project_versions
  author       TEXT NOT NULL,    -- name of the client token that asked
  reason       TEXT NOT NULL,
  created_at   INTEGER NOT NULL,
  outcome      TEXT CHECK (outcome IN ('approved', 'rejected')),
  decided_by   TEXT,             -- name of the browser, or the Hub's machine
  decided_at   INTEGER,
  version      INTEGER,          -- what it became
  CHECK ((outcome IS NULL) = (decided_by IS NULL) AND (outcome IS NULL) = (decided_at IS NULL) AND (outcome IS 'approved') = (version IS NOT NULL))
) STRICT;
-- A client's next change of a project replaces the one that still waits.
CREATE UNIQUE INDEX project_proposals_waiting ON project_proposals (project_id, author) WHERE outcome IS NULL;
-- What the owner has read is what gets approved.
CREATE TRIGGER project_proposals_stay BEFORE UPDATE OF id, project_id, base_version, spec, author, reason, created_at ON project_proposals BEGIN SELECT RAISE(ABORT, 'a proposal never changes'); END;
CREATE TRIGGER project_proposals_decided_once BEFORE UPDATE ON project_proposals WHEN OLD.outcome IS NOT NULL BEGIN SELECT RAISE(ABORT, 'a proposal is decided once'); END;
CREATE TRIGGER project_proposals_kept BEFORE DELETE ON project_proposals WHEN OLD.outcome IS NOT NULL BEGIN SELECT RAISE(ABORT, 'a decided proposal is kept'); END;

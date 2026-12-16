-- The browsers that were paired with the Hub (ADR-0022). One of a name has a session at a time.
CREATE TABLE browsers (
  id         TEXT PRIMARY KEY,
  name       TEXT NOT NULL,
  hash       BLOB NOT NULL, -- SHA-256; the session itself is never stored
  created_at INTEGER NOT NULL,
  revoked_at INTEGER
) STRICT;
CREATE UNIQUE INDEX browsers_name ON browsers (name) WHERE revoked_at IS NULL;

-- The codes that wait for their browser. A code that was used is gone.
CREATE TABLE pairings (
  id         TEXT PRIMARY KEY,
  name       TEXT NOT NULL,
  hash       BLOB NOT NULL, -- SHA-256; the code itself is never stored
  expires_at INTEGER NOT NULL
) STRICT;

-- Where a browser reaches the Hub, for the link that hubd browser prints. The running Hub
-- writes it. At most one row.
CREATE TABLE addresses (
  id      INTEGER PRIMARY KEY CHECK (id = 1),
  local   TEXT NOT NULL,
  tailnet TEXT NOT NULL -- empty without one
) STRICT;

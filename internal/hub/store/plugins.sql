-- The plugins that the user approved. The manifest is the file as it was then,
-- byte for byte: a plugin whose plugin.yaml differs does not start.
CREATE TABLE plugins (
  id          TEXT PRIMARY KEY,
  dir         TEXT NOT NULL, -- absolute
  manifest    BLOB NOT NULL,
  approved_at INTEGER NOT NULL
) STRICT;

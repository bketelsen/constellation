-- The notifications of browsers (ADR-0024).

-- The key that shows push services that a message is from this Hub. At most one row.
CREATE TABLE push_key (
  id  INTEGER PRIMARY KEY CHECK (id = 1),
  key BLOB NOT NULL -- the private key, 32 bytes
) STRICT;

-- The browsers that want notifications.
CREATE TABLE push_subscriptions (
  browser_id TEXT PRIMARY KEY REFERENCES browsers (id),
  endpoint   TEXT NOT NULL UNIQUE, -- the address of the browser at its push service; whoever knows it can write to it
  public_key BLOB NOT NULL,        -- of the browser, for the encryption
  auth       BLOB NOT NULL,        -- a secret that the Hub shares with the browser
  pos        INTEGER NOT NULL      -- what waits since an event after this one is new to the browser
) STRICT;

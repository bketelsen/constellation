-- The notifications of browsers (ADR-0024).

-- The key that shows push services that a message is from this Hub. At most one row.
CREATE TABLE push_key (
  id  INTEGER PRIMARY KEY CHECK (id = 1),
  key BLOB NOT NULL -- the private key, 32 bytes
) STRICT;

-- The browsers that want notifications. One session can have several: Safari gives a copy of its
-- session to an app that is installed from it, and both have notifications of their own.
CREATE TABLE push_subscriptions (
  endpoint   TEXT PRIMARY KEY,     -- the address at the push service; whoever knows it can write to it
  browser_id TEXT NOT NULL REFERENCES browsers (id),
  public_key BLOB NOT NULL,        -- of the browser, for the encryption
  auth       BLOB NOT NULL,        -- a secret that the Hub shares with the browser
  pos        INTEGER NOT NULL      -- what waits since an event after this one is new to the browser
) STRICT;

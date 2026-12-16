-- A drain stops the Hub from giving out new work until its time comes. At most one is
-- stored, and it survives a restart of the Hub. A drain whose time has passed is no
-- drain: nothing has to end it.
CREATE TABLE drain (
  id     INTEGER PRIMARY KEY CHECK (id = 1),
  reason TEXT NOT NULL,
  since  INTEGER NOT NULL,
  until  INTEGER NOT NULL
) STRICT;

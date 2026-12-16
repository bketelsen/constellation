-- Each issue that the owner let the Hub open at GitHub (ADR-0030), from before the Hub asks for it. The text is
-- not here: a page that asks again sends it again. A row stays, so that no card of the chief opens a second issue.
CREATE TABLE new_issues (
  ord        INTEGER PRIMARY KEY,
  id         TEXT NOT NULL UNIQUE, -- that of the change. The issue at GitHub has it in a comment
  request    TEXT NOT NULL,        -- as in changes
  offer      TEXT NOT NULL,        -- the card of the chief
  project_id TEXT NOT NULL,
  repo       TEXT NOT NULL,
  browser    TEXT NOT NULL,
  at         INTEGER NOT NULL,     -- when the Hub asked GitHub
  number     INTEGER NOT NULL DEFAULT 0, -- 0: not known
  refused    TEXT NOT NULL DEFAULT ''    -- why GitHub did not open it
) STRICT;
CREATE INDEX new_issues_offer ON new_issues (offer);

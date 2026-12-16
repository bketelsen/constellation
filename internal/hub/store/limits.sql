-- The plan or the key of a model has limits of its own. A task that meets one has not
-- failed at its work, so it is marked, and no task of its provider starts for a while.
ALTER TABLE tasks ADD COLUMN limited INTEGER NOT NULL DEFAULT 0;

-- When the current step of a delivery has to end, also while the delivery waits for something
-- that takes less time.
ALTER TABLE deliveries ADD COLUMN step_until INTEGER NOT NULL DEFAULT 0;

CREATE TABLE provider_pauses (
  provider TEXT PRIMARY KEY,
  until    INTEGER NOT NULL
) STRICT;

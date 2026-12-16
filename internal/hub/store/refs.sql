-- The references that a run of the chief was given with its records (ADR-0030), as JSON. An answer can
-- have no other. Turns from before have none.
ALTER TABLE chief_turns ADD COLUMN refs TEXT NOT NULL DEFAULT '{}';

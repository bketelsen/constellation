-- How often the newest run of a turn of the chief has used a tool (ADR-0030).
ALTER TABLE chief_turns ADD COLUMN calls INTEGER NOT NULL DEFAULT 0;

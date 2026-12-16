-- The place of a delivery in the order that the owner gives the work: a lower one comes first.
-- A new delivery goes to the end. Places can be negative, and say nothing once it has ended.
ALTER TABLE deliveries ADD COLUMN place INTEGER NOT NULL DEFAULT 0;
UPDATE deliveries SET place = ord;
-- By ord, which only grows, while a place only gets lower: so a new one is always the last one. The
-- trigger does it, because a Hub of the version before can still run when this is applied.
CREATE TRIGGER deliveries_place AFTER INSERT ON deliveries
BEGIN UPDATE deliveries SET place = NEW.ord WHERE ord = NEW.ord; END;

-- The queued tasks in the order they run: by priority, and then by age. Only the steps of
-- deliveries change places among themselves, so that they stand in the order of the deliveries.
-- All others keep the place that their age gives them.
CREATE VIEW queue (task_id, run_order) AS
WITH waiting AS (
  SELECT t.id, t.priority, t.ord, d.place, d.id IS NOT NULL AS step
  FROM tasks t LEFT JOIN deliveries d ON d.task_id = t.id
  WHERE t.state = 'queued'
), places AS (
  SELECT priority, ord, step, row_number() OVER (PARTITION BY priority, step ORDER BY ord) AS n FROM waiting
), steps AS (
  SELECT id, priority, step, row_number() OVER (PARTITION BY priority, step ORDER BY place, ord) AS n FROM waiting
)
SELECT steps.id, row_number() OVER (ORDER BY places.priority, places.ord)
FROM steps JOIN places ON places.priority = steps.priority AND places.step = steps.step AND places.n = steps.n;

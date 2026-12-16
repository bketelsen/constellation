-- The title and the text that a delivery had when something was said about its commit. A
-- review counts only for those that it has read. Older results have none, so a commit of
-- theirs is reviewed again.
ALTER TABLE delivery_results ADD COLUMN title TEXT NOT NULL DEFAULT '';
ALTER TABLE delivery_results ADD COLUMN body TEXT NOT NULL DEFAULT '';

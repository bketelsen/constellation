-- The paired browser in which the owner approved it. Empty for a label.
ALTER TABLE delivery_approvals ADD COLUMN browser TEXT NOT NULL DEFAULT '';

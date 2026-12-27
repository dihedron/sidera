-- The events of old runs are deleted, and the page of the run says so.
ALTER TABLE runs ADD COLUMN expired boolean NOT NULL DEFAULT false;

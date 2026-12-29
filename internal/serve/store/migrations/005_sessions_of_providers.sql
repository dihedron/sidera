-- What the provider calls the session, for when it ends there.
ALTER TABLE sessions ADD COLUMN sid text NOT NULL DEFAULT '';

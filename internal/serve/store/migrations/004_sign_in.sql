-- People who sign in through a provider (.specs/sidera-sign-in.md).
ALTER TABLE users ADD COLUMN last_seen_at timestamptz; -- the last sign-in

-- What the provider of the user needs to be asked again about them, sealed with
-- a key that only the browser's cookie gives; when it was asked, and when it
-- last answered.
ALTER TABLE sessions ADD COLUMN state bytea;
ALTER TABLE sessions ADD COLUMN asked_at timestamptz NOT NULL DEFAULT now();
ALTER TABLE sessions ADD COLUMN answered_at timestamptz NOT NULL DEFAULT now();

-- Requests for a run that came with a key: the same one again gives the same
-- run. A worker deletes them after a day.
CREATE TABLE requests (
    account text        NOT NULL,
    user_id bigint      NOT NULL,
    key     text        NOT NULL, -- that the client chose
    hash    bytea       NOT NULL, -- of the request
    run     bigint      NOT NULL,
    made_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (account, user_id, key),
    FOREIGN KEY (account, user_id) REFERENCES users (account, id) ON DELETE CASCADE,
    FOREIGN KEY (account, run) REFERENCES runs (account, id) ON DELETE CASCADE
);

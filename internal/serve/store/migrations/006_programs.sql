-- Programs that call the API are users of the provider 'program', without a
-- password. Of a token there is its SHA-256 only.
CREATE TABLE tokens (
    account  text        NOT NULL,
    id       bigint      GENERATED ALWAYS AS IDENTITY,
    user_id  bigint      NOT NULL,
    name     text        NOT NULL,
    hash     bytea       NOT NULL,
    networks cidr[]      NOT NULL, -- from where it counts; empty: from everywhere
    made_at  timestamptz NOT NULL DEFAULT now(),
    ends_at  timestamptz NOT NULL,
    used_at  timestamptz, -- to the hour
    PRIMARY KEY (account, id),
    UNIQUE (account, hash),
    UNIQUE (account, user_id, name),
    FOREIGN KEY (account, user_id) REFERENCES users (account, id) ON DELETE CASCADE
);

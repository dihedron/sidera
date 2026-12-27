-- People, groups, sessions, rights and the audit log.
-- Every table has the account, first in its key and in every foreign key.

CREATE TABLE users (
    account       text        NOT NULL,
    id            bigint      GENERATED ALWAYS AS IDENTITY,
    provider      text        NOT NULL DEFAULT 'local',
    subject       text        NOT NULL, -- who it is to the provider, for good; of local users, the name
    name          text        NOT NULL, -- for people: providers may have the same, or change it
    password_hash text,       -- of local users only
    must_change   boolean     NOT NULL DEFAULT false,
    disabled      boolean     NOT NULL DEFAULT false,
    created_at    timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (account, id),
    UNIQUE (account, provider, subject)
);

-- The groups of two providers are different groups, whatever their names.
CREATE TABLE groups (
    account  text   NOT NULL,
    id       bigint GENERATED ALWAYS AS IDENTITY,
    provider text   NOT NULL DEFAULT 'local',
    name     text   NOT NULL,
    PRIMARY KEY (account, id),
    UNIQUE (account, provider, name)
);

CREATE TABLE members (
    account  text   NOT NULL,
    group_id bigint NOT NULL,
    user_id  bigint NOT NULL,
    PRIMARY KEY (account, group_id, user_id),
    FOREIGN KEY (account, group_id) REFERENCES groups (account, id) ON DELETE CASCADE,
    FOREIGN KEY (account, user_id) REFERENCES users (account, id) ON DELETE CASCADE
);

CREATE TABLE sessions (
    account    text        NOT NULL,
    token_hash bytea       NOT NULL,
    user_id    bigint      NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    seen_at    timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (account, token_hash),
    FOREIGN KEY (account, user_id) REFERENCES users (account, id) ON DELETE CASCADE
);

-- Sign-ins that failed, by user and by address: who is a hash of either.
CREATE TABLE attempts (
    account  text        NOT NULL,
    who      bytea       NOT NULL,
    failures integer     NOT NULL,
    last_at  timestamptz NOT NULL,
    PRIMARY KEY (account, who)
);

CREATE TABLE grants (
    account  text   NOT NULL,
    id       bigint GENERATED ALWAYS AS IDENTITY,
    user_id  bigint,
    group_id bigint,
    role     text   NOT NULL,
    kind     text   NOT NULL,
    object   bigint NOT NULL, -- 0 for the whole account
    PRIMARY KEY (account, id),
    UNIQUE NULLS NOT DISTINCT (account, user_id, group_id, role, kind, object),
    CHECK ((user_id IS NULL) <> (group_id IS NULL)),
    CHECK ((kind = 'account') = (object = 0)),
    FOREIGN KEY (account, user_id) REFERENCES users (account, id) ON DELETE CASCADE,
    FOREIGN KEY (account, group_id) REFERENCES groups (account, id) ON DELETE CASCADE
);

-- Who did what. The user is a name and no reference: the entry outlives it.
CREATE TABLE audit (
    account text        NOT NULL,
    id      bigint      GENERATED ALWAYS AS IDENTITY,
    at      timestamptz NOT NULL DEFAULT now(),
    actor   text        NOT NULL,
    source  text        NOT NULL,
    action  text        NOT NULL,
    object  text        NOT NULL,
    result  text        NOT NULL,
    PRIMARY KEY (account, id)
);

CREATE FUNCTION audit_is_kept() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'the audit log is only added to';
END
$$;

CREATE TRIGGER audit_is_kept BEFORE UPDATE OR DELETE OR TRUNCATE ON audit
    FOR EACH STATEMENT EXECUTE FUNCTION audit_is_kept();

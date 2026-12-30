-- Notices of what happens (.specs/sidera-serve-notices.md).

-- The channels of the workers: what the pages may offer, and no more. Their
-- addresses and secrets stay with the workers.
CREATE TABLE channels (
    account text        NOT NULL,
    name    text        NOT NULL,
    kind    text        NOT NULL,
    domains text[]      NOT NULL, -- of e-mail: where it may go
    seen_at timestamptz NOT NULL DEFAULT now(), -- when a worker last had it
    PRIMARY KEY (account, name)
);

-- What goes where. A rule belongs to a voyage, to a project, or else to the
-- whole account.
CREATE TABLE rules (
    account    text   NOT NULL,
    id         bigint GENERATED ALWAYS AS IDENTITY,
    voyage_id  bigint,
    project_id bigint,
    events     text[] NOT NULL,
    channel    text   NOT NULL, -- a name: the channel may go, and come back
    addresses  text[] NOT NULL, -- of e-mail; else none
    PRIMARY KEY (account, id),
    CHECK (voyage_id IS NULL OR project_id IS NULL),
    CHECK (cardinality(events) > 0),
    FOREIGN KEY (account, voyage_id) REFERENCES voyages (account, id) ON DELETE CASCADE,
    FOREIGN KEY (account, project_id) REFERENCES projects (account, id) ON DELETE CASCADE
);
CREATE INDEX rules_of_voyages ON rules (account, voyage_id);
CREATE INDEX rules_of_projects ON rules (account, project_id);

-- A message to one place. The text is not here: the worker that sends it writes
-- it.
CREATE TABLE notices (
    account    text        NOT NULL,
    id         bigint      GENERATED ALWAYS AS IDENTITY,
    key        uuid        NOT NULL DEFAULT gen_random_uuid(), -- its ID for whoever gets it
    at         timestamptz NOT NULL DEFAULT now(),
    event      text        NOT NULL,
    channel    text        NOT NULL,
    address    text        NOT NULL, -- '' but for e-mail
    rules      bigint[]    NOT NULL, -- that led to it; they may be gone
    voyage_id  bigint      NOT NULL, -- 0: about none. Voyages and projects may be gone
    voyage     text        NOT NULL,
    project_id bigint      NOT NULL,
    project    text        NOT NULL,
    schedule   text        NOT NULL,
    zone       text        NOT NULL, -- of the schedule
    run        bigint, -- NULL: about none
    run_state  text        NOT NULL,
    held       integer     NOT NULL, -- how many like it were not sent since the last one
    state      text        NOT NULL DEFAULT 'due' CHECK (state IN ('due', 'sent', 'given up')),
    tries      integer     NOT NULL DEFAULT 0,
    next_at    timestamptz NOT NULL DEFAULT now(),
    sent_at    timestamptz,
    error      text        NOT NULL DEFAULT '', -- why the last try failed, in our words
    PRIMARY KEY (account, id),
    FOREIGN KEY (account, run) REFERENCES runs (account, id) ON DELETE CASCADE
);
CREATE INDEX notices_due ON notices (account, next_at) WHERE state = 'due';
CREATE INDEX notices_of_rules ON notices USING gin (rules);

-- When a place last heard of an event of a voyage or, with voyage_id 0, of a
-- project; and how many it did not hear of since.
CREATE TABLE told (
    account    text        NOT NULL,
    voyage_id  bigint      NOT NULL,
    project_id bigint      NOT NULL,
    event      text        NOT NULL,
    channel    text        NOT NULL,
    address    text        NOT NULL,
    at         timestamptz NOT NULL DEFAULT now(),
    held       integer     NOT NULL DEFAULT 0,
    held_until_then integer NOT NULL DEFAULT 0, -- those that the message of at speaks of
    PRIMARY KEY (account, voyage_id, project_id, event, channel, address)
);

-- The second message about a question that nobody answers was made.
ALTER TABLE runs ADD COLUMN reminded boolean NOT NULL DEFAULT false;

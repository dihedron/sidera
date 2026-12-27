-- Projects, fleets, voyages and runs.

CREATE TABLE projects (
    account   text   NOT NULL,
    id        bigint GENERATED ALWAYS AS IDENTITY,
    name      text   NOT NULL,
    directory text   NOT NULL, -- of the server's machine: the development mode
    PRIMARY KEY (account, id),
    UNIQUE (account, name)
);

-- A fleet has one home: a source of a project, or the tables below.
CREATE TABLE fleets (
    account    text   NOT NULL,
    id         bigint GENERATED ALWAYS AS IDENTITY,
    name       text   NOT NULL,
    project_id bigint,
    source     text,
    PRIMARY KEY (account, id),
    UNIQUE (account, name),
    CHECK ((project_id IS NULL) = (source IS NULL)),
    FOREIGN KEY (account, project_id) REFERENCES projects (account, id)
);

-- What host() and group() take, as in a fleet file in JSON.
CREATE TABLE hosts (
    account  text   NOT NULL,
    fleet_id bigint NOT NULL,
    name     text   NOT NULL,
    spec     jsonb  NOT NULL,
    PRIMARY KEY (account, fleet_id, name),
    FOREIGN KEY (account, fleet_id) REFERENCES fleets (account, id) ON DELETE CASCADE
);

CREATE TABLE host_groups (
    account  text   NOT NULL,
    fleet_id bigint NOT NULL,
    name     text   NOT NULL,
    spec     jsonb  NOT NULL,
    PRIMARY KEY (account, fleet_id, name),
    FOREIGN KEY (account, fleet_id) REFERENCES fleets (account, id) ON DELETE CASCADE
);

CREATE TABLE voyages (
    account    text   NOT NULL,
    id         bigint GENERATED ALWAYS AS IDENTITY,
    name       text   NOT NULL,
    project_id bigint NOT NULL,
    file       text   NOT NULL,
    entry      text   NOT NULL,
    fleet_id   bigint NOT NULL,
    params     jsonb  NOT NULL, -- the values that whoever runs it cannot give
    hosts      text   NOT NULL, -- the selection that --limit takes; '' for all
    PRIMARY KEY (account, id),
    UNIQUE (account, name),
    FOREIGN KEY (account, project_id) REFERENCES projects (account, id),
    FOREIGN KEY (account, fleet_id) REFERENCES fleets (account, id)
);

-- A run, from the moment somebody asks for it. It outlives its voyage.
CREATE TABLE runs (
    account     text        NOT NULL,
    id          bigint      GENERATED ALWAYS AS IDENTITY,
    voyage_id   bigint,
    voyage      text        NOT NULL, -- its name
    mode        text        NOT NULL CHECK (mode IN ('apply', 'simulate')),
    params      jsonb       NOT NULL,
    state       text        NOT NULL DEFAULT 'queued'
                CHECK (state IN ('queued', 'running', 'interrupted', 'succeeded', 'failed', 'aborted', 'refused')),
    message     text        NOT NULL DEFAULT '', -- why it was refused, failed or stopped
    asked_by    bigint      NOT NULL, -- whose rights are checked again when it starts
    asked_name  text        NOT NULL,
    asked_at    timestamptz NOT NULL DEFAULT now(),
    cancel      boolean     NOT NULL DEFAULT false,
    resume      boolean     NOT NULL DEFAULT false,
    rerun       boolean     NOT NULL DEFAULT false, -- operations cut short, too
    run_id      text        NOT NULL DEFAULT '', -- of the engine, from its first start
    worker      bigint      NOT NULL DEFAULT 0, -- the advisory lock of the one that has it
    part        integer     NOT NULL DEFAULT 0, -- grows with each start of a process
    started_at  timestamptz,
    ended_at    timestamptz,
    changed     integer     NOT NULL DEFAULT 0,
    PRIMARY KEY (account, id),
    FOREIGN KEY (account, voyage_id) REFERENCES voyages (account, id) ON DELETE SET NULL (voyage_id)
);

CREATE INDEX runs_waiting ON runs (account, id) WHERE state IN ('queued', 'running');

CREATE TABLE events (
    account text    NOT NULL,
    run     bigint  NOT NULL,
    part    integer NOT NULL,
    seq     bigint  NOT NULL,
    event   json    NOT NULL, -- jsonb refuses \u0000, which a host may print
    PRIMARY KEY (account, run, part, seq),
    FOREIGN KEY (account, run) REFERENCES runs (account, id) ON DELETE CASCADE
);

-- What courses say of themselves: the web process asks, a worker answers.
CREATE TABLE courses (
    account    text        NOT NULL,
    project_id bigint      NOT NULL,
    file       text        NOT NULL,
    entry      text        NOT NULL,
    asked_at   timestamptz NOT NULL DEFAULT clock_timestamp(),
    told_at    timestamptz, -- the asked_at that the answer is for
    course     json,
    error      text        NOT NULL DEFAULT '',
    PRIMARY KEY (account, project_id, file, entry),
    FOREIGN KEY (account, project_id) REFERENCES projects (account, id) ON DELETE CASCADE
);

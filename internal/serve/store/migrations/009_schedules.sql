-- Voyages at set times. A worker asks for the run when next_at has come, with
-- the rights of a program.
CREATE TABLE schedules (
    account   text        NOT NULL,
    id        bigint      GENERATED ALWAYS AS IDENTITY,
    voyage_id bigint      NOT NULL,
    name      text        NOT NULL,
    spec      text        NOT NULL, -- the five fields of cron
    zone      text        NOT NULL, -- such as Europe/Rome
    mode      text        NOT NULL CHECK (mode IN ('apply', 'simulate')),
    params    jsonb       NOT NULL, -- besides those of the voyage
    program   bigint      NOT NULL, -- the user whose rights count
    late      integer     NOT NULL CHECK (late BETWEEN 1 AND 1440), -- minutes after which a time is left out
    enabled   boolean     NOT NULL DEFAULT true,
    next_at   timestamptz, -- NULL: off, or no time is left
    last_at   timestamptz, -- the last time that came
    last_run  bigint, -- what it started
    last_note text        NOT NULL DEFAULT '', -- or why nothing
    PRIMARY KEY (account, id),
    UNIQUE (account, voyage_id, name),
    FOREIGN KEY (account, voyage_id) REFERENCES voyages (account, id) ON DELETE CASCADE,
    FOREIGN KEY (account, program) REFERENCES users (account, id) ON DELETE CASCADE
);

-- A run outlives its schedule, and so keeps its name.
ALTER TABLE runs ADD COLUMN schedule_id bigint, ADD COLUMN schedule text NOT NULL DEFAULT '';
CREATE INDEX runs_of_schedules ON runs (account, schedule_id) WHERE schedule_id IS NOT NULL;

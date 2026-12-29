-- Runs that wait for a person (.specs/sidera-approve.md §4).
ALTER TABLE runs DROP CONSTRAINT runs_state_check;
ALTER TABLE runs ADD CONSTRAINT runs_state_check
    CHECK (state IN ('queued', 'running', 'waiting', 'interrupted', 'succeeded', 'failed', 'aborted', 'refused'));
ALTER TABLE runs
    ADD COLUMN question jsonb, -- the last one that the run ended to wait for
    ADD COLUMN reply    jsonb, -- to that question; NULL: none yet
    ADD COLUMN waits    integer  NOT NULL DEFAULT 0, -- the parts that ended with a question, and not with a worker
    ADD COLUMN askers   bigint[] NOT NULL DEFAULT '{}', -- those who asked for the run before asked_by resumed it
    ADD COLUMN hosts    text; -- the fleet of the database when the run began: it goes on with that one
CREATE INDEX runs_with_question ON runs (account, id) WHERE state = 'waiting';

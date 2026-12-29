# Voyages at set times

Status: **done** (approved on 2026-12-29, with the points at the end). Backlog B-64. Step 5 of [sidera-serve.md](sidera-serve.md).

## 1. Purpose

A voyage runs by itself at the times that somebody set: a backup every night, a check of certificates every Monday, or a simulation every morning that shows what has drifted. Today that takes a cron job somewhere else, with a token, which nobody sees in `sidera serve`.

Not here: hosts that are kept converged all the time; runs that start after another run or after an event (a program asks for those through the API); notifications (B-65); schedules in the API.

## 2. Decisions

| Question | Choice | Why |
| --- | --- | --- |
| Whose rights count | Those of a **program**, chosen when the schedule is made | A program does not leave the company. The rights of a person can depend on a provider, which is only asked while they are signed in, so a schedule in their name would outlive them |
| Who makes schedules | An administrator, as with voyages | A schedule is a run for ever, not one run. It needs no new role |
| How times are written | A cron expression of five fields, with a time zone by name (`Europe/Rome`); the page shows the next five times before it is saved | Everybody who runs servers knows it, and it is one field. The five times show a mistake at once |
| The run before is not over | The new one is **left out** | Two runs of one voyage would wait for each other's hosts, and a queue of old ones helps nobody |
| A time was missed, as no worker ran | It runs once, if it is late by an hour at most, a limit that each schedule can change; otherwise it is left out | A backup that is ten minutes late is right. One of last night at noon may not be |
| Which commit | The one that is approved when the time comes | As for every run. A schedule never runs what nobody approved |

## 3. A schedule

It belongs to one voyage, and has:

- a name, for the pages and the audit log;
- the expression and its time zone;
- the mode, `simulate` or `apply`;
- values for the parameters that the voyage leaves open; a secret is a reference, as everywhere;
- the program whose roles count;
- how late it may start, from one minute to 24 hours;
- whether it is on. Off, it keeps its settings, and starts nothing for the times that pass.

A voyage has 20 schedules at most. When a voyage is removed, its schedules go too.

**When the clocks change:** a time that does not exist, such as 02:30 on the night when summer time begins, runs when the clock has jumped. One that comes twice runs the first time only. An expression that names no hour (`*/15 * * * *`) goes on through both.

## 4. How it runs

Each schedule holds the next time at which it is due. Every worker looks for those that are due when it looks for runs, every few seconds. In one transaction it:

1. locks the schedule, passing over one that another worker has;
2. checks that the time is not too late, and that no run of this schedule is queued, running, interrupted or, with B-47, waiting for a person;
3. asks for the run, in the way that a request through the API does: the rights of the program, the approved commits, the parameters and the limit on runs that wait;
4. writes the next time.

So several workers never start one time twice, and a worker that dies in the middle leaves the schedule due for the next one. The clock is that of the database, not of the workers. The rights are checked again when the run is taken, as for every run.

An **interrupted** run stops its schedule until a person resumes it or gives it up, because the hosts may be half done. To give up is an action of its own on the page of the run: a program that asks twice to cancel, as the first answer was lost, must not end a run that can be resumed. A failed run does not.

If the run cannot be asked for, because the program was disabled, lost its role or no commit is approved, the schedule keeps the reason and goes on to its next time.

## 5. The pages

- The page of a voyage lists its schedules: when, mode, program, next time, and what happened the last time: a link to the run, or why there was none.
- An administrator adds, changes, turns off and removes them there. Whoever can see the voyage sees them.
- The form shows the next five times, in the time zone of the schedule and in that of the reader.
- A run that a schedule asked for says so, with its name, on its page and in the list of runs.

The audit log records changes to schedules, each run that one asks for, with the program and the schedule, and each time that was left out, with the reason.

## 6. Tables

`schedules`: `account`, `id`, `voyage_id`, `name`, `spec`, `zone`, `mode`, `params`, `program`, `late`, `enabled`, `next_at`, `last_at`, `last_run`, `last_note`. `runs` gets `schedule_id` and `schedule`, its name, since a run outlives its schedule.

The expression is read by `github.com/robfig/cron/v3`, which is in the binary already through DBOS. The names of the time zones go into the binary (`time/tzdata`), as the machine may have none.

## 7. Threat model

| Threat | Mitigation | What remains |
| --- | --- | --- |
| Somebody without the right to run a voyage does so through a schedule | Only administrators make schedules; the program's rights are checked when the run is asked for and when it starts | |
| A schedule goes on after the person who made it has left | It runs as a program, which administrators see and can disable; the page of the program lists its schedules | Somebody has to look |
| A program can now do more than its tokens allow | A schedule uses roles and no token, so the networks of a token do not count. A program needs no token for this | Use a program of its own for schedules |
| Whoever writes to the database adds a schedule | None beyond those of `sidera-serve.md` §8: they could ask for a run directly | As there |
| Many schedules, or one every minute, fill the queue | One run of a schedule at a time, 20 schedules for each voyage, and the limit on the runs of a program that wait | |
| An expression costs much to compute, or never comes (`0 0 30 2 *`) | A limit on its length; one without a next time is refused. A fuzz target reads expressions and zones | |
| The clock of the database is wrong | The page shows the next time | The times are as wrong as that clock |

## 8. Tests

- The times: tables for both changes of the clock in `Europe/Rome`, and in a zone that has none; a fuzz target.
- Two workers and one due schedule, many times over: one run each time.
- Left out: too late, the run before queued, running or interrupted. Refused: a disabled program, a lost role, no approved commit; the next time is right after each.
- Rights: the table of roles in `sidera-serve.md` §9 gets the actions on schedules.
- In a real browser: add one, see the next times, turn it off, see its run.
- The soak of `sidera-serve-soak.md` gets schedules every minute, so that faults hit them: no time runs twice, and each one has a run or a reason.

## 9. Approved

1. A schedule has the rights of a program, not of the person who makes it.
2. Only administrators make schedules.
3. A time is left out while the run before is not over, an interrupted one included.
4. A missed time runs once, if it is late by an hour at most, unless set otherwise.

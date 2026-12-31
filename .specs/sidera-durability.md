# Runs that can be resumed: DBOS on PostgreSQL

- **Status:** Approved, 2026-12-27
- **Backlog:** B-1
- **Spec sections:** core engine §12, whose DBOS mapping this replaces (section 3); §4 (secrets), §10 (leases), §13 (command line)

## 1. Goal

A run that stops halfway (the controller restarts, the network goes, the operator closes the laptop) goes on with `sidera course resume RUN_ID`, from any controller that reaches the database. Operations that ended are not repeated: their recorded results are used again.

Without `state.url` nothing changes: no database, no resume.

## 2. What stays out

- Automatic takeover of a run whose controller died: an operator resumes it.
- SQLite, and any other database.
- Resuming after the course, its modules, its parameters or its fleet changed. That is a new run.
- DBOS's queues, schedules, dashboard (Conductor) and paid features.

## 3. What a probe showed

Core engine §12 makes each fan-out body a *child* workflow. A probe on 2026-12-27, with DBOS Transact for Go 1.11.0 on PostgreSQL 17, crashed a run with a fan-out of six tasks and resumed it:

| Mapping | Runs that resumed |
| --- | --- |
| Each task is a child workflow of the task above (§12 today) | 0 of 4 |
| Each task is a top-level workflow, one application version for all runs | 6 of 6, but two were finished by another controller's process |
| The same, with the run ID as application version | 8 of 8, at the same time |

- DBOS numbers the children of a workflow in the order they start. A fan-out starts them in any order, so a replay finds a different child under the same number and fails.
- DBOS hands an interrupted workflow to any process with the same application version. A task of sidera is a function of a running course, so another process cannot run it.

The third mapping is the design.

## 4. Design

### 4.1 Mapping

| Sidera | DBOS |
| --- | --- |
| A run | Workflow `RUN_ID` |
| A `parallel`, `serial` or `spawn` body | Top-level workflow `RUN_ID/TASK_ID`, started from the root context, never from the workflow of the task above |
| An operation call | Step of its task's workflow. Calls within a task are sequential, so their numbers do not change |
| `wait_for`, the pauses of `retry` and `serial`, a `spawn` | Steps too: a resumed run does not wait again, and does not look for a host that is gone since |
| The end of a fan-out, or of a batch | Step of the task above: how each host ended (ok, failed, cancelled or skipped) |
| The end of a task | The last step of its workflow |
| Resolving a secret, asking for a masked parameter | Not recorded: done again on resume |
| Application version and executor ID | The run ID, so that a process only ever picks up its own run |

DBOS keeps the records and finds the workflows that did not end; it does not run the course. **A resumed run executes the course again from its start**, and each step that is recorded returns its outcome instead of being made. The values that tasks return are therefore not recorded: they are computed again. The function of a workflow lends its context to the task and waits until the task is over, so it does not matter that DBOS may start it before the course gets there.

A failure policy stops tasks at a moment that depends on timing, and a replay has another timing. So once a fan-out has ended, a replay starts the hosts that were started, stops none, and gives each the recorded end. A task that had ended does no step it did not record: it is stopped there.

An interruption is treated as a crash: the workflows are left unfinished, and an operation that the interruption cut short is not recorded.

The `Durability` interface has the name, host and call site of a step, `Begin` for the intent of section 4.3, and `State`, which tells what is recorded of a step. `internal/durability/dbos` is the only package that imports DBOS.

### 4.2 What is recorded

- **Of a run:** the hashes of the course, its modules, `sidera.lock`, the shell library, the parameters and the fleet; the names of masked parameters; the versions of sidera and of DBOS. No secret, and no hash of one.
- **Of an operation:** its result or its error, with the error's kind, so that `trap` and `on_error` take the same path again.
- Everything of an operation is **sealed** with AES-256-GCM under `state.key`. The run, task and position are authenticated with it, so a row cannot be read, changed or moved to another place.

A result larger than 1 MiB once sealed fails the operation with `too_large`, and names `file.fetch` as the way to bring large data back.

### 4.3 The operation in flight

DBOS records a step when it ends, not when it starts. For an operation that is not idempotent, sidera first records an *intent*, a step of its own, when the operation has the host's lock and is about to act. On resume:

| Recorded | What happens |
| --- | --- |
| The result | It is returned; the host is not touched |
| Nothing | The operation runs |
| The intent, no result | It may have run. Resume refuses to start, naming the host, the operation and the call site of each. `--rerun-inflight` runs them again |

An idempotent operation has no intent, and runs again: it looks before it changes.

An operation whose work can be found again, such as `cmd.sh` with `detach = True`, has an intent that says so (`sidera-detached-commands.md` §5). It does not stop a resume: the call is made again, and told that it may have been made before. Only if it finds nothing does the run stop, as in the last row.

A file made by `file.tempdir` is gone when a run is interrupted in an orderly way. A resumed run would find a recorded path that no longer exists, so directories of `file.tempdir` are kept when a durable run is interrupted, and removed when it ends: what a call leaves for the end of the run is recorded with its result. Discarding a run contacts no host, so it leaves them.

### 4.4 One controller for a run

A controller holds a PostgreSQL advisory lock on the run for as long as it works on it, on a connection of its own. A pooler that hands a connection to several clients in turn (PgBouncer in transaction mode) breaks this: connect to PostgreSQL itself. A second lock lets one controller at a time make or upgrade the tables. A second `resume` is refused and says so. A controller that loses the connection which holds the lock starts no further operation, and ends as interrupted. The leases on the hosts stay the second guard; a lease held under the same run ID counts as the run's own.

If the database cannot be reached when an operation ends, sidera tries for one minute, then ends as interrupted. That operation is then one in flight.

### 4.5 A call that is repeated finds what it had made

**Approved, 2026-12-27.** The chaos run on the BSDs found a directory of `file.tempdir` left in `/tmp`: `SIGTERM` came after the host had made it and before sidera had its name. The resumed run repeated the call and made another directory, and nothing knew of the first. A kill or a lost database at that moment does the same, on any system.

Each call therefore has a key, the same when a resumed run repeats the call:

- A run draws a random secret of 256 bits when it starts. It is in the sealed header of a durable run, and in memory only otherwise. It is never in the logbook or in an event.
- The key of a call is the HMAC-SHA256, cut to 128 bits, of its task ID and its position under that secret, so nobody on a host can guess it before it is used.
- The plugin protocol gains one field, `CallRequest.key`, and the SDK `Ctx.Key()`. A plugin may use it wherever a service takes an idempotency token.

`file.tempdir` makes `/tmp/.sr.KEY`. It leaves the removal for the end of the run first, and makes the directory after that. If the directory exists already, it must be a real directory of the same user, and is used again; anything else is an error. The staging directory of `file.unpack` is named in the same way.

What remains:

- A run that is cut short and never resumed leaves its directories, as before (section 4.3).
- `file.unpack` that is cut between the unpacking and the removal of its staging directory leaves that directory: the repeated call sees that `creates` exists, and does nothing.
- A `file.tempdir` that timed out, in a run that is cut short later, leaves its directory, unless a later operation of the same task succeeded: only calls that succeed have scriptlets recorded, their own and those left before them.

## 5. Command line and configuration

```
sidera course apply main.star --state postgres://sidera@db.example.org/sidera?sslmode=verify-full
sidera course resume RUN_ID [--rerun-inflight] [-p NAME=VALUE for masked parameters]
sidera logbook list --state ...       # adds: resumable, and the last step it recorded
sidera logbook discard RUN_ID         # removes what the database holds of a run
```

- `state.url`, `state.password` and `state.key` are as in §12. A password inside the URL is refused, and so is any `sslmode` but `verify-full`, except for a Unix socket.
- `state.key` is a secret reference to 32 bytes in base64. Without it a durable run does not start. It and `state.password` take `env:` and `file:` only: a run is looked up before the plugins start.
- The tables are in the schema `sidera`. The first run makes them, or `state.migrate: false` leaves that to an administrator.
- What the database holds of a run that succeeded is removed after `state.keep` (default `168h`), by the next run that starts; under `sidera serve`, a worker removes it each hour, a week after the end. Runs that can be resumed stay until they are resumed or discarded.
- `course simulate` and `course test` never use the database.
- An interrupted run exits with 4 (aborted), as today, and prints the command that resumes it.
- A run that waits for a person (`approve`, [sidera-approve.md](sidera-approve.md)) ends in the same way, and goes on with `--approve` or `--refuse`. Asking and the answer are two steps, so the time to answer counts from the first asking.

## 6. Threat model

| Threat | Mitigation |
| --- | --- |
| Whoever reads the database learns what hosts answered | Results are sealed. Task IDs, host names, operation names and times are not, and the manual says so |
| Whoever writes to the database steers a run | A changed, moved or invented result fails authentication and stops the resume. Deleting rows makes operations run again, which only the database's own permissions prevent |
| Results of one run are used for another | The run ID is authenticated with each result |
| The key leaks | It opens the results in the database, and allows forging them. It is held in memory only, and is not in the logbook or in events. A new key applies to new runs |
| Two controllers work on one run | Advisory lock, then the leases on the hosts |
| Another user of a host makes the directory of a call first, to read or steer what goes in it | The key is unguessable, and a directory that is a link or belongs to another user is refused |
| A changed course is resumed | The hashes differ: refused, naming what changed |
| DBOS sends data elsewhere | No Conductor URL or key is ever set, and its variables in the environment are ignored |
| An upgrade of DBOS changes how it recovers | The version is pinned. The probe of section 3 becomes a test that runs on every upgrade, and a run is resumed only by the DBOS version that started it |

## 7. Tests

- PostgreSQL runs in a container, reached through its Unix socket.
- **Random programs**, with failure policies that stop tasks at any moment, are stopped every few steps and resumed, against a store in memory. Each ends as recorded, and a replay does nothing again.
- A course with every type of output, a secret, a retry and a caught failure is stopped after each step and resumed.
- **Crash at every operation:** the process of a run with a fan-out, a `spawn` and a failing host is killed before and after each operation in turn, and resumed by another process. The result equals that of a run without a crash.
- Two controllers for a run, a lock that is lost, a database that stops answering; on the lab, a failover of a Patroni cluster of the library.
- Tampering: each byte of a stored result changed, results swapped between tasks and between runs. A fuzz target for the decoder.
- `file.tempdir` cut before, during and after its scriptlet, by a cancelled call and by a killed process, then resumed: one directory while the run lasts, none after it. A link, a file or another user's directory at that path is refused.
- Lab: the kill-and-resume runs against real hosts; then an overnight chaos run.
- Cost, measured: the time per operation and the size of the binary. The probe suggests a few milliseconds and about 3 MB more than a plain PostgreSQL driver.

## 8. Alternative

A journal of our own is two tables on the PostgreSQL driver: it would record starts as well as ends, need no intent, and pull in fewer modules. DBOS is kept, as asked: its migrations, retries and recovery are maintained and tested by others. The interface leaves the choice open.

## 9. Steps

1. The `dbos` implementation, sealing, and the tests of crashes: no command yet.
2. `--state`, `course resume`, the logbook commands, the manual.
3. Lab and chaos runs, then the release. Done on 2026-12-27 with 0.15.0: four hours, 2030 runs, 1163 cuts, none bad (`sidera-lab.md` §7).

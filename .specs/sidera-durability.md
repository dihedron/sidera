# Runs that can be resumed: DBOS on PostgreSQL

- **Status:** Proposed, 2026-12-27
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
| Resolving a secret, asking for a masked parameter | Not recorded: done again on resume |
| Application version and executor ID | The run ID, so that a process only ever picks up its own run |

On resume, DBOS may start a recorded task before the course has reached it. Such a task waits until the course supplies its body.

The `Durability` interface stays as it is. `internal/durability/dbos` is the only package that imports DBOS.

### 4.2 What is recorded

- **Of a run:** the hashes of the course, its modules, `sidera.lock`, the shell library, the parameters and the fleet; the names of masked parameters; the versions of sidera and of DBOS. No secret, and no hash of one.
- **Of an operation:** its result or its error, with the error's kind, so that `trap` and `on_error` take the same path again.
- Everything of an operation is **sealed** with AES-256-GCM under `state.key`. The run, task and position are authenticated with it, so a row cannot be read, changed or moved to another place.

A result larger than 1 MiB once sealed fails the operation with `too_large`, and names `file.fetch` as the way to bring large data back.

### 4.3 The operation in flight

DBOS records a step when it ends, not when it starts. For an operation that is not idempotent, sidera first records an *intent*, a step of its own. On resume:

| Recorded | What happens |
| --- | --- |
| The result | It is returned; the host is not touched |
| Nothing | The operation runs |
| The intent, no result | It may have run. Resume stops before it, naming the host, the operation and the call site. `--rerun-inflight` runs it again |

An idempotent operation has no intent, and runs again: it looks before it changes.

A file made by `file.tempdir` is gone when a run is interrupted in an orderly way. A resumed run would find a recorded path that no longer exists, so directories of `file.tempdir` are kept when a durable run is interrupted, and removed when it ends or is discarded.

### 4.4 One controller for a run

A controller holds a PostgreSQL advisory lock on the run for as long as it works on it. A second `resume` is refused and says so. A controller that loses the connection which holds the lock starts no further operation, and ends as interrupted. The leases on the hosts stay the second guard; a lease held under the same run ID counts as the run's own.

If the database cannot be reached when an operation ends, sidera tries for one minute, then ends as interrupted. That operation is then one in flight.

## 5. Command line and configuration

```
sidera course apply main.star --state postgres://sidera@db.example.org/sidera?sslmode=verify-full
sidera course resume RUN_ID [--rerun-inflight] [-p NAME=VALUE for masked parameters]
sidera logbook list --state ...       # adds: resumable, and the operation it stopped at
sidera logbook discard RUN_ID         # removes what the database holds of a run
```

- `state.url`, `state.password` and `state.key` are as in §12. A password inside the URL is refused, and so is any `sslmode` but `verify-full`, except for a Unix socket.
- `state.key` is a secret reference to 32 bytes in base64. Without it a durable run does not start.
- The tables are in the schema `sidera`. The first run makes them, or `state.migrate: false` leaves that to an administrator.
- What the database holds of a run that succeeded is removed after `state.keep` (default `168h`), by the next run that starts. Runs that can be resumed stay until they are resumed or discarded.
- `course simulate` and `course test` never use the database.
- An interrupted run exits with 4 (aborted), as today, and prints the command that resumes it.

## 6. Threat model

| Threat | Mitigation |
| --- | --- |
| Whoever reads the database learns what hosts answered | Results are sealed. Task IDs, host names, operation names and times are not, and the manual says so |
| Whoever writes to the database steers a run | A changed, moved or invented result fails authentication and stops the resume. Deleting rows makes operations run again, which only the database's own permissions prevent |
| Results of one run are used for another | The run ID is authenticated with each result |
| The key leaks | It opens the results in the database, and allows forging them. It is held in memory only, and is not in the logbook or in events. A new key applies to new runs |
| Two controllers work on one run | Advisory lock, then the leases on the hosts |
| A changed course is resumed | The hashes differ: refused, naming what changed |
| DBOS sends data elsewhere | No Conductor URL or key is ever set, and its variables in the environment are ignored |
| An upgrade of DBOS changes how it recovers | The version is pinned. The probe of section 3 becomes a test that runs on every upgrade, and a run is resumed only by the DBOS version that started it |

## 7. Tests

- The scheduler's and the language's tests run against both implementations; PostgreSQL runs in a container.
- **Crash at every step:** a course with a fan-out, a `spawn`, a `trap` and a failing host is killed after each operation in turn, and resumed. The result and the state of the hosts equal those of a run without a crash, and each operation that ended ran once.
- The same with two controllers resuming at once, with the database restarted during a run, and with a failover of a Patroni cluster of the library.
- Tampering: each byte of a stored result changed, results swapped between tasks and between runs. A fuzz target for the decoder.
- Lab: the kill-and-resume runs against real hosts; then an overnight chaos run.
- Cost, measured: the time per operation and the size of the binary. The probe suggests a few milliseconds and about 3 MB more than a plain PostgreSQL driver.

## 8. Alternative

A journal of our own is two tables on the PostgreSQL driver: it would record starts as well as ends, need no intent, and pull in fewer modules. DBOS is kept, as asked: its migrations, retries and recovery are maintained and tested by others. The interface leaves the choice open.

## 9. Steps

1. The `dbos` implementation, sealing, and the tests of crashes: no command yet.
2. `--state`, `course resume`, the logbook commands, the manual.
3. Lab and overnight chaos run, then the release.

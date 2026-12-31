# sidera: the soak of the server

Status: **run** three times (approved 2026-12-28; section 9), the last with one defect found, which 0.26.2 fixes. It completes step 3 of `sidera-serve.md`: production mode has been tried with one PostgreSQL and one killed worker, and not with a replicated database, a load balancer or random failures over hours.

## 1. Purpose

Eight hours of runs while parts of the installation are killed, cut off and restarted at random. It looks for:

- a step that is done twice, or lost, when a worker or the leader of the database goes;
- a run that stays queued or running for ever;
- audit entries that are lost, or a person who is signed out or refused without a reason;
- leaks in the processes of the two roles.

## 2. The installation

Everything is in an LXD project of its own, `sidera-serve-lab`, on a network of its own. It needs about 9 GiB of memory; the host has 17 GiB free with the other labs up.

| Machines | What | Memory |
| --- | --- | --- |
| `pg1` to `pg3`, virtual machines | PostgreSQL with Patroni and etcd, from `patroni-lxd` 0.12.0; replication is synchronous | 1.5 GiB each |
| `lb`, container | HAProxy: ends TLS for the pages, adds `X-Forwarded-For`, checks `/healthz` | 128 MiB |
| `web1`, `web2`, containers | the package of the release, `--role web`, `proxy: true` | 256 MiB each |
| `wk1` to `wk3`, containers | the package of the release, `--role worker`, `runs: 4` | 768 MiB each |
| `git`, container | the repository of the project, over SSH | 128 MiB |
| `t1` to `t6`, containers | the targets, Debian and Alpine | 128 MiB each |

The two roles name the three hosts of PostgreSQL in `state.url`, with `target_session_attrs=read-write` and `sslmode=verify-full`.

## 3. The load

A driver on the host uses the pages through `lb`, as people do: it has six users, signs in, asks for runs, follows some of them live, cancels some, and resumes those that wait for a person. Two to eight runs are under way at any time. The voyages:

- **ledger**: 30 steps on two targets. Each step appends its number to a file with the name of the run, with an operation that *acts*. The file is the proof of what was done.
- **state**: 30 steps that *ensure* a state, so that a run goes on without a person after a crash.
- **long**: steps of 20 seconds, so that a fault meets an operation in flight. They have `detach = True` since 0.27.0, so that a resumed run goes on without a person.
- **broken**: a course that fails on purpose, and must be reported as failed.

Two programs ask for four runs in ten over the API, as `sidera-serve-api.md` §7 wants. They ask until there is an answer, with the same `Idempotency-Key`; three times in ten they ask twice at once. Two thirds of these runs are followed, half with `wait` and half as a stream of events that goes on after a break.

Two schedules run the voyage *state* each minute, one applied and one simulated, with the rights of a third program (`sidera-serve-schedules.md` §8). People and programs leave its two targets alone.

Every half hour the driver pushes a commit, has it approved, and goes on with it.

## 4. The faults

One every 2 to 6 minutes, at random from a seed that is logged. In half of the cases the next one does not wait for the recovery from the one before.

| Fault | What must happen |
| --- | --- |
| A worker killed (`SIGKILL`), or its container | another worker takes its runs within a minute |
| A worker stopped in order | its runs are interrupted and go on elsewhere |
| A worker cut off from the database for 10 s to 3 min, while it still reaches the targets | it stops its runs by itself; no step of theirs that is recorded is done again |
| The leader of PostgreSQL killed, or stopped through `patroni/stop.star` | the pages answer again within 2 minutes, and runs go on |
| A standby, or a member of etcd, killed | nothing that a person would see |
| A web process killed, or both | sessions survive; the live view connects again |
| `lb` restarted; its certificate renewed | the same |
| A target restarted | its run fails and names the host, or goes on |
| 300 ms of latency and 5% loss at the database, for 2 minutes | slower, and nothing else |
| `rsyslog` stopped on a web machine | the pages answer as before |

## 5. What is checked

After every fault, and all of it again at the end:

1. **No step twice.** In the ledger, a step has one line. The only exception is a step in flight when its run was cut short, which a person had done again on purpose, and the page of the run named it.
2. **No step lost.** A run that succeeded has every line, in order.
3. **Every run ends**, or waits for a person and says why. No run is queued or running for more than 10 minutes without progress. A run whose workers were lost five times stops, as documented, and counts as a wait.
4. **One worker at a time** for a run: the parts of its events do not overlap.
5. **The audit log is whole**: it has every request that the driver saw accepted, and every one that was refused.
6. **The driver gets no 500** outside the 2 minutes after a fault of the database or of the web processes.
7. **No secret** in a log, an event or syslog: the values of the lab are searched for in all of them.
8. **No leak**: after the first hour, the memory, the file descriptors and the connections to the database of each process grow by less than 20%.

9. **What a program asks for is there once**: one run for each key, the one that every answer named, also when the web processes were killed in between. A stream that ended had every event of the run, once and in order.

10. **A time comes once**: the audit log has at most one entry for each minute of a schedule, which started a run or says why not; as many runs as entries that started one; and no gap of more than 10 minutes.

11. **Everybody is told**: a webhook of the driver, which refuses or ignores three messages out of ten, gets a message for each run that ended and that nobody cancelled, or for the one that speaks of those held back. Each minute the driver lets the hour pass in which a place hears of an event only once, so that there are many. None is given up, or due for more than 5 minutes; each has the right signature. One that comes twice, as a worker was killed after it sent it, is counted.

12. **What ran is shown**: a run that succeeded in one part has an event for each command on each host, the script, and the request that its course made. For one run in ten the viewer opens the tabs of a command and of a request.

A break of 1, 2, 4, 5, 7, 10 or 11, or of a run that is there twice or not at all, stops the run at once, and leaves everything standing. The others are counted and reported.

## 6. Schedule

- **By day:** the lab and the driver, with tests for the checks of section 5, each of which must catch a fault that is planted. Then a rehearsal of 30 minutes with every kind of fault once.
- **At 22:00:** the run, 8 hours, under `systemd-run --user`, so that it outlives the session. It starts only if the rehearsal passed, and 10 GiB of memory and 30 GiB of disk are free.
- **Every hour:** one line with the runs, the faults, the breaks, the memory and the disk.
- **In the morning:** the report. The lab is removed if nothing broke.

A failure of the product is written up with its seed and fixed in a pull request with a test. The run starts again on the fixed code if at least 3 hours are left before 07:00.

## 7. Threats

- The faults act by name, and only in the project `sidera-serve-lab`; the driver refuses to start if its project is another. Traffic is cut inside the containers, never on the host.
- All keys, passwords and certificates are made for the lab, kept in a directory that Git ignores, and removed with it.
- The pages listen on the network of the lab only.

## 8. What it does not cover

Sign-in through LDAP, OpenID Connect or SAML (B-46), an upgrade from one release to the next under load, more than three workers, and the BSDs.

## 9. Results

### 9.1 The third run, with notices, commands and requests

Run on 2026-12-30 from 21:37, for 8 hours, on the released 0.26.1; seed 1798663037.

| | |
| --- | --- |
| Runs | 3,811 ended and were checked: 3,604 succeeded, 207 failed, all but 4 for a reason that the course or the fault explains |
| Asked for by programs | 1,114, of which 298 were asked for twice with the same key and ran once |
| Started by a schedule | 951 times; 11 times were left out, as the run before was not over |
| Cut short and gone on | 157 runs, one of them in five parts; 153 of those waited for a person, as they should |
| Notices | 1,581 arrived, none of them twice, though the receiver refused 594 tries |
| Tabs of commands, requests and responses opened | 809, each with what the step did |
| Faults | 113, of all 16 kinds |
| Requests that failed | 138 |
| Breaks of section 5 | **4, of one cause** |

The cause: the leader of the database was killed, and a worker took over a run whose steps on one host were all recorded. It replayed them, so it never connected to that host, and never gave back the lease that the first worker had taken there. The run succeeded, and the host stayed taken for the rest of the ten minutes of the lease: four other runs failed there. No step was lost or done twice. Since 0.26.2 a resumed run takes the lease of such a host again, and gives it back at its end.

The rehearsal before it had a break that was not of sidera: other virtual machines wrote so much to the same disk that etcd waited 9.7 seconds for one write, and with it every commit of the database.

A web process needs 64 MiB for each password that it checks: with several sign-ins at once one had 208 MiB, and 17 MiB a few minutes later.

### 9.2 The second run, with programs and schedules

Run on 2026-12-29 from 22:00, for 8 hours, on `main` before 0.24.0 (`8339833`); seed 1798578038.

| | |
| --- | --- |
| Runs | 3,785 ended and were checked: 3,573 succeeded, 212 failed for a reason that the course or the fault explains |
| Asked for by programs | 1,134, of which 332 were asked for twice with the same key and ran once |
| Started by a schedule | 950 times; 12 times were left out, as the run before was not over |
| Cut short and gone on | 162 runs, one of them in five parts; 154 of those waited for a person, as they should |
| Faults | 109, of all 16 kinds |
| Requests that failed | 96 |
| Breaks of section 5 | **none**, with the checks 9 and 10, and with the connections of each process judged by check 8 |

Not in it: courses that wait for a person with `approve()`, which the driver does not have yet.

### 9.3 The first run

This run was before the programs and schedules of section 3 and the checks 9 and 10 came.

Run on 2026-12-28 from 18:46, for 8 hours, with sidera 0.19.1 and the LXD plugin 0.8.0; seed 1798480002.

| | |
| --- | --- |
| Runs | 2,972 ended and were checked: 2,785 succeeded, 187 failed for a reason that the course or the fault explains |
| Cut short and gone on | 189 runs, one of them in five parts; 177 of those waited for a person, as they should |
| Faults | 108, of all 16 kinds. The longest were a worker cut off (171 s) and the leader of PostgreSQL killed (117 s) |
| Requests that failed | 99, all within two minutes of a fault of the database, the web processes or the network |
| Breaks of section 5 | **none** |
| Memory of a process | 20 to 30 MB from the first hour to the last |

What it does not prove: no leak of connections. The checks of this run noted only the connections of each machine, which follow the load, and judged none. A sampler beside the run counted those of each process for the last three and a half hours, and found none that grew; few processes live for two hours among so many faults. The next run judges them itself.

Found, and changed in the lab during the run: HAProxy gave `/healthz` one second, while the server gives the database three. A slow network took both web servers out of service at once. The check has 5 seconds since 22:28, and the manual says so.

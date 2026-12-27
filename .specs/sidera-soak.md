# sidera: the soak run

Status: **draft** (2026-12-24), for approval. The soak run of plan M10 (rules 10, 14 and 15).

## 1. Purpose

A run of several hours that stresses sidera the way a fleet does, and finds what short tests cannot:

- leaks: memory, file descriptors, goroutines, SSH connections and plugin processes;
- races, by running the `-race` build part of the time;
- drift: a course that stops converging, or a simulation whose prediction differs from the apply that follows;
- failure handling under faults: hosts that vanish, slow or lossy networks, full disks, killed plugins and a killed controller.

## 2. The targets

- **The lab VMs** of `sidera-lab.md` (seven distributions), with their snapshots.
- **48 LXD containers** in the lab's project, `sidera-lab`, on the lab's network (the lab's own fleet selects `user.sidera-lab`, so it does not see them): 32 Alpine and 16 Debian. They are cheap targets, so one run fans out to about 55 hosts with `forks = 50`. Each Alpine container has 128 MiB of memory and each Debian one 384 MiB (Debian at 192 MiB was OOM-killed in cloud-init), so they take about 10 GiB in all. The host has 16 CPUs, about 14 GiB of free memory and 290 GB free on `/data` today. `soak.sh preflight` checks that 6 GiB of memory and 20 GB of disk are free, and refuses to start otherwise.

`soak.sh up` makes the containers, and `soak.sh down` removes them. The containers and the chaos never touch anything outside the project `sidera-lab`, and they act only on instances whose names begin with `soak-` or that are lab machines (§7).

## 3. The workloads

One iteration takes 10 to 15 minutes. It runs these steps in order, with the parameters drawn from a seed that is logged, so a failing iteration can be run again:

1. **Converge.** `course apply soak.star` on every host. From the second iteration on, the expected changed count is exactly the number of changes the chaos step made (step 4). In a quiet iteration, it is 0.
2. **Predict.** `course simulate --detailed-exitcode` right before the apply of step 1 must predict the same set of operations that will change, host by host.
3. **Check statically.** `course preflight` and `course test` of the soak courses. Both must pass, and their outputs must be the same every time.
4. **Drift.** `chaos.star` changes 1 to 10 targets at random:
   - it deletes or edits a managed file, or changes its mode or owner;
   - it stops a managed service;
   - it removes a managed package;
   - it deletes a managed user.

   It records each change. The next converge must fix exactly those.
5. **Faults during a run.** In one iteration out of three, a second process starts one fault while a converge runs, chosen at random from:
   - `sshd` stopped on a container, then started again;
   - a container restarted, or a VM rebooted;
   - 300 ms of latency and 5% packet loss on a container's interface (`tc netem`), for 2 minutes;
   - the container's traffic dropped (`iptables DROP`), past `--op-timeout`;
   - a target's `/tmp` or root disk filled, then freed;
   - the std plugin process killed (`SIGKILL`).

   What is expected: the run ends, with no hang past `--timeout`. Each error names the host, the operation and the call site, and its kind is one of the documented ones (`unreachable`, `timeout`, `missing_tool`...). The hosts that were not hit converge. A killed plugin leaves no zombie or orphan. The next converge, without the fault, fixes the hosts that were hit.
6. **Controller killed.** In one iteration out of four, `SIGKILL` reaches sidera itself in the middle of a converge, after a random number of its operations; an iteration whose kill came after the run's end fails. The next run must either wait for the lease and report the run that holds it, or take the lease over once it has expired (10 minutes). It must not touch a host that another live run holds. The run after that converges. Durable execution on PostgreSQL is not in this version (`durability.Open` refuses it), so replay after a crash is out of scope here. It comes back with B-tier durability.
7. **Two runs at once.** In one iteration out of four, two converges start on overlapping halves of the fleet. Each host must be changed by one run only. The other run reports the lease on that host and ends failed, or waits, as its options say.
8. **Plugin churn.** The LXD plugin creates, changes and deletes 5 `soak-x-N` instances through `lxd.instance`, and simulates first. Leftovers are counted (§4).
9. **Limits.** One course of the iteration:
   - makes outputs over the 16 KiB caps;
   - starts 500 futures with `retry` and `attempt`;
   - reaches a step budget on purpose, and must fail with the budget's error;
   - renders 1,000 templates.

`soak.star` uses most of the core operations: `cmd`, `file`, `user`, `pkg`, `service`, `facts`, `http`, `local.read` and `template.render`. It also uses futures across hosts, and `PerHost` results.

## 4. What is measured

Each iteration appends one JSON line to `.soak/RUN/iterations.jsonl` with:

- the seed, the steps run, the fault, and every exit code;
- the changed counts, expected and seen, by host;
- wall time per run, and the 50th and 99th percentiles of the operations' durations, from the run's events;
- for each sidera process: peak RSS, open file descriptors and threads, sampled every second from `/proc`. Also the number of plugin processes alive after the run, which must be 0;
- the leftovers on the targets: a run must leave no file in `/tmp`, no process and no lease that its successor finds held (spec §10, minimal footprint);
- the size of the logbook, and the free disk and memory of the host.

The run uses the release build for three iterations out of four, and a `-race` build for the fourth. A data race report is a failure.

## 5. When to stop

A **product failure** stops the run:

- a changed count other than the expected one;
- a prediction that differs from the apply;
- a hang past `--timeout`;
- an error that does not name its host or operation;
- a leftover, or a leak trend;
- a race report, or a panic.

A **leak trend** is RSS or file descriptors growing by more than 20% between the second and the last hour at the same step, after the warm-up hour.

On a product failure, the driver stops and keeps everything: the iteration, its seed, the logbook and the state of the targets. Per rule 15, the hourly check then decides whether to fix the bug and start again on the fixed code.

A **lab failure** is fixed in the lab, and the run goes on: the host runs out of disk, a VM does not boot, or LXD fails.

## 6. Running it

```bash
test/lab/soak/soak.sh preflight          # resources, the lab up, sidera built (release and -race)
test/lab/soak/soak.sh up                 # the 48 containers
SOAK_HOURS=8 test/lab/soak/soak.sh run   # the loop; the deadline or the first failure ends it
test/lab/soak/soak.sh report [RUN]       # the summary (JSON): failures, modes, RSS, fds, durations
test/lab/soak/soak.sh down               # the containers removed
```

`soak.sh` is bash (checked with shellcheck), its settings in `SOAK_*` variables, its state in `.state/` and its runs in `.soak/`, neither versioned. A `set -e` exit names its line in the run's `status`, so no stop is silent. The driver is the only shell part. The workloads and the chaos are courses (`soak.star`, `chaos.star`, `limits.star`, `churn.star`), so the soak is also a long test of the language.

The run is started outside the agent's session, under `systemd-run --user --unit sidera-soak`, so that it outlives the session that started it: the first night's run, a background task of the session, died with it.

**The overnight run:** about 8 hours, about 60 iterations (one in four waits out a lease), unattended. It starts in the evening, as rule 14 asks. A scheduled check every hour (rule 15) reports in one line: iterations done, failures, the RSS and file descriptors trend, and the host's disk and memory. The morning report is `soak.sh report`, summarised in the PR or the README of the M10 milestone.

## 7. Threat notes

- The chaos runs as root on lab instances. Each of its actions names its target by instance name. The driver refuses a target that is not in `sidera-lab`, or whose name is not a lab machine and does not begin with `soak-`. Nothing reaches the host's own network or other LXD projects: `tc` and `iptables` act inside the instance.
- No real secret is used. The passwords and keys of the soak are made by `soak.sh up` in `.soak/`, and are not versioned. They exercise the redactor: the report greps every event, log and record of the night for their values, and any match is a product failure.
- A fault that outlives its iteration, such as a netem rule or a filled disk, is undone by the driver's cleanup on every exit, including Ctrl-C. `soak.sh down` restores the VMs' snapshots.

## 8. Acceptance

1. 8 hours, or 35 iterations, with no product failure. Or else the failures are found, fixed and covered by a test, and a rerun of 2 hours passes.
2. The morning report shows:
   - the RSS and file descriptors trend, which must be flat;
   - the slowest operations;
   - the faults injected, and how each ended.
3. Every fault kind of §3 was injected at least twice.

## 9. Questions

1. 48 containers, or more? Memory is the limit: about 14 GiB is free now, with other labs up. Proposed: 48. A later night can try 150, with veho's and ligo's labs down.
2. Should a controller killed in the middle of a run (§3, step 6) be in the first night, given that the lease's 10 minutes slow the iteration? Proposed: yes, one iteration in four. The driver waits out the lease, which shows that takeover works.

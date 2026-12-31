# Commands that survive a lost connection

Status: **approved** and built, 2026-12-31. Backlog B-13; closes the open question "Long commands" of section 14 of [sidera-core-engine.md](sidera-core-engine.md).

## 1. The fault

A command that takes an hour, such as a restore, a large build or a migration of a database, runs inside the SSH session that started it. When the session goes, so does the command, and what it had done is not known.

Measured on 2026-12-31 on AlmaLinux 9, Rocky Linux 9 and 10, Debian 13, Ubuntu 24.04 and 26.04 and Alpine: a script that writes a line each second was started through `sudo`, and its connection was cut after some five seconds. On all seven it died within a line or two: of the line that it could not write any more. `sshd` ends nothing by itself where there is no terminal, so a command that says nothing goes on, but nobody learns how it ends.

For a durable run it is worse. `cmd.run` and `cmd.sh` act each time, so a run whose worker is lost during one stops as `interrupted`, and a person has to look at the host and decide whether to do it again. In the soak of 0.26.1, 153 of the 157 runs that were cut short waited for a person for this reason.

## 2. What a course writes

```python
cmd.sh(h, src = "restore.sh", args = [dump], detach = True, _timeout = "3h", _become = True)
```

- `detach = True` is a new argument of `cmd.run` and `cmd.sh`, `False` by default. The call still waits for the end of the command, and returns `exit_code`, `stdout` and `stderr` as it does now. Concurrency stays with `spawn` and `parallel`.
- The command no longer depends on the connection. If the connection is lost, sidera connects again and goes on waiting.
- If the worker, or the terminal with a durable run, is lost, the resumed run finds the command and goes on waiting for it. It is not started twice, and nobody is asked.
- `_timeout` bounds the command on the host itself, so that one that nobody comes back to ends too.

Not in `cmd.query`, which is short and can be repeated, nor in `cmd.raw`, which has no shell library. `cmd.ensure` is left out for now (section 8).

## 3. On the host

Nothing is installed. The host must be able to tell the group of a process: from `/proc` on Linux, with `ps` elsewhere. One that cannot refuses with `missing_tool`, before anything starts.

1. The first script makes the directory `/tmp/.sr.KEY`, mode `0700`, of the user that runs the command. KEY is the key of the call (`sidera-durability.md` §4.5): the same when a resumed run repeats the call, and nobody can guess it. If the directory is there already, it must be a real directory of the same user; the command in it is then the one to wait for.
2. It starts the command in the background, without the descriptors of the connection and deaf to `HUP`, and ends. `sshd` gives every session a process group of its own, so this group is the command and its children, and can be ended as one; `setsid` is not needed. In the directory are the numbers of the process and of its group, the ID of the boot, the start time, the two outputs, what the command reads on its standard input, and at the end the exit code, put in place with a rename.
3. Another script waits for the exit code for up to a minute, and is called again until it is there. A lost connection makes the call wait and connect again, until `_timeout`. The start itself is tried again for one minute only: a host that was never there must not hold the run up.
4. The last one hands over the result. The directory is removed at the end of the run, because this answer can be lost on its way too.

The text of the script and its secret variables are not written to a file, and are not in the arguments of a process: they reach the command as they do now, through standard input and the environment.

Each output is kept up to 1 MiB, as now; the rest is read and dropped, so that a talkative command neither stops nor fills `/tmp`. What a script gives to `sr_log` and `sr_warn` goes to its standard error, as there may be no engine to take it.

**Measured**, on the same seven machines, as `deploy` and through `sudo`: a command started this way, and one started with `setsid`, went on to its end after the session was over, in 14 cases of 14. Three of the machines set `use_pty` for `sudo`, and Ubuntu 26.04 has `sudo-rs`. `KillUserProcesses` of systemd is off on the six that have systemd.

**Ending it.** The command is ended as a group: `TERM`, then `KILL` ten seconds later. The form must be `kill -s TERM -- -PID`: `dash` refuses `kill -TERM -- -PID`, and would leave the command running on Debian and Ubuntu.

## 4. When it ends early

| What happens | The command | The call |
| --- | --- | --- |
| The connection is lost, and comes back | goes on | goes on waiting |
| `_timeout` passes, or seven days without one | is ended, on the host itself. The limit counts from its start, also after a resume | fails with `timeout` |
| The run fails elsewhere, or a person cancels it | is ended at the end of the run | cancelled |
| A durable run is interrupted: its worker is stopped or lost, or its database | goes on, up to `_timeout` | the resumed run waits for it |
| The same without a state store | goes on, up to `_timeout` | nobody comes back to it |
| The host restarts | is gone | fails with `lost`, once the host answers; or with `exit_code`, 143, if the shutdown left the command the time to end |
| The process is killed by somebody | is gone | fails with `lost` |

Ending the command at the end of the run needs nothing new. The first script leaves the clean-up for the end of the run, before it starts the command, as `file.tempdir` does. That clean-up already runs however a run ends, except when a durable run is interrupted.

## 5. In the engine

An operation that acts has an *intent* recorded before it starts, and a resume that finds an intent without a result refuses (`sidera-durability.md` §4.3). With `detach` it goes on instead:

| Recorded | On the host | What happens |
| --- | --- | --- |
| The intent, no result | The directory of the call | The call waits for its command |
| The intent, no result | No such directory: the host restarted, or the command was never started | As today: the run stops as `interrupted`, and names the host, the operation and the call site. `--rerun-inflight`, or "run again" on the page, starts it |

So sidera never guesses. In the plugin protocol:

- `Operation.found_again`, a string: the name of the argument with which a call can be found again. The registry refuses a name that is not a `bool` argument of an operation that acts.
- `CallRequest.again`, a bool: a call with this key may have been made before. In the SDK, `Ctx.Again()`.

Plugins may use them too: a cloud's API that takes a token for each request has the same property.

`course preflight`, `simulate` and the marks do not change: the operation still acts, and a simulation predicts a change.

## 6. Threat model

| Threat | Mitigation | What remains |
| --- | --- | --- |
| Another user of the host makes the directory first, to be waited for or to read the outputs | The name is 128 bits that nobody can guess; mode `0700`; the owner is checked, and a link is refused | Root, and the same user, can do all of it, as now |
| Another user reads secrets in `ps` or in a file | Section 3: neither the script nor its variables are written down | The outputs, and the standard input, are in files of mode `0600` until the run ends. A command that prints a secret leaves it there until then; if nobody comes back, until somebody deletes the directory |
| A command goes on for ever after its controller died | Its own limit on the host, from `_timeout` | A command that makes a session of its own (`setsid`, a daemon) leaves the group, as one can now |
| A process number that was used again is taken for the command, or killed | The process number counts only with the boot ID and the start time of the process | |
| The host works for an interrupted run while another run takes it: the lease lasts ten minutes, and nobody renews it | The interrupted run says so on its page and in its message | Two runs may touch the host at once, until the command ends. A course that cannot bear this checks for itself, as with any program that a host runs on its own |
| A host answers with a false exit code | None: root on a host can answer anything about it | As now |

## 7. Tests, first

- **Shell**, for each shell that the tests find: start twice with one key gives one command; the exit code; both outputs, also above 1 MiB; the limit; a directory of somebody else and a link are refused; the end of a command with children.
- **Engine**, with and without a database: a resume that finds the command, one that does not, `--rerun-inflight` in both cases; the registry's refusals; a course that ends while a command runs.
- **`make lab`**, `make lab-vms`: the connection is cut during a command, as the login user and through `sudo`; the host restarts during one.
- **`make lab-bsd`**: the same, with the group from `ps`, and `dd` on OpenBSD, whose `head` cannot count bytes.
- **The lab of `sidera serve`**: the voyage `long` with `detach`, under "worker killed" and "leader killed". The run must go on without a person, and the ledger must hold each step once.
- No fuzz target: what comes from the host is one of five words, compared as a whole.

Coverage of the change: 80% or more. The manual, `cmd.md` and the page on troubleshooting are changed with it.

## 8. Left out

- **`cmd.ensure`**: its second call looks first, so a resume repeats it without a person. But if its command is still running, a second one starts. It can take the same argument later.
- **Output while the command runs** on the page of a run.
- **A list of the commands** that were left on hosts.
- **Many commands at once** from one call: `spawn` does that.

## 9. The rest of the engine's backlog

Approved together with this:

| Item | Decision | Why |
| --- | --- | --- |
| B-27, comparison with Ansible | Next, with a short spec of its own | It finds faults in what is there. It changes `test/` only |
| B-15, changing a user without `usermod`; versions with pacman | Close it | `pkg.package(h, "shadow")` before the change is one line, and the error names the package. sidera would otherwise edit `/etc/passwd` by itself. The repositories of Arch hold one version of each package |
| B-6, lease takeover through `become` | Close it | It matters only if several login users work on one host. No lab and no soak has met it, and the error says what to remove |
| B-4, Windows targets | After the identity and the k3s cluster, with a study first | Every operation is a shell script today, so each needs a second one in PowerShell. Windows Server has OpenSSH now, so WinRM may not be needed at all |

## 10. Approved on 2026-12-31

1. `detach = True` on `cmd.run` and `cmd.sh`; the call still waits (section 2).
2. An interrupted durable run leaves the command running, up to its `_timeout`, and finds it again (sections 4 and 5).
3. When the command cannot be found, a person decides, as today (section 5).
4. The rest of the engine's backlog as in section 9.

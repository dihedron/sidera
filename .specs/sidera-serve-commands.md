# The commands that ran on a host

Status: approved on 2026-12-30, with the points of section 8, and built the same day. Backlog B-75. An addition to [sidera-serve.md](sidera-serve.md) and to the events of [sidera-core-engine.md](sidera-core-engine.md) §11.

## 1. Purpose

The page of a run shows what a command printed, in the tabs `stdout` and `stderr`. It does not show the command. Whoever looks at a run should be able to see all that sidera did on a host, also when an operation such as `package.installed` did it with scripts that the course does not hold. A third tab, `command`, shows that.

Not here:

- What happens inside a program that a script starts. The page shows the script and its arguments, not a trace of the system calls or of each line (`set -x` would print secrets).
- Operations that run on the controller, such as those of the plugins `lxd` and `openstack`. They call an API and run no command on a host: their requests are a specification of their own, [sidera-plugin-requests.md](sidera-plugin-requests.md).
- The same view in a terminal (`sidera logbook show`). The data will be in the events file, and a flag can come later.

## 2. What there is today

An operation runs one or more scripts on its host. `cmd.ensure` runs up to three: the check, the change, the check again. Each script leaves an event `exec` with its name, its SHA-256, the interpreter, the other user if there is one, the exit code, the time and the output. The text of the script and its arguments are not recorded, so no page can show them, and those of runs that are over cannot be recovered.

## 3. Events

**`exec` gets the arguments.** `args` is the list of them, `env` the names of the variables without their values, and `stdin_bytes` the size of what the script read on its standard input. The arguments are recorded as a list, before any quoting, because the redactor would not recognise a secret that quoting has changed.

**A new event, `script`,** has the text of a script: `script_sha256`, `script` (its name) and `text`. It is sent once per run, plugin and hash, before the first `exec` that names it. A resumed run is a new process and sends it again. The text is cut after 256 KiB, not after the 16 KiB of the other fields: half a script is no answer to what ran.

Recording the text with every `exec` would be simpler, but costly. In 40 runs of the labs there were 4462 executions, and only 207 different scripts, counted per run.

**Two more things leave an `exec`:** the search for the tools of a host (`features`, with their names) and a wait for a port, a path or a text (`wait`, once for the whole wait, with what it waited for).

`srlib`, the shell library that comes before every script, is not recorded: it is the same for all, and its hash is in the event already. Connecting to a host and its lease belong to no operation, and stay as they are.

## 4. The page

Every operation that ran something on a host has the small + at its left, also when it printed nothing. It opens three tabs: `command`, `stdout`, `stderr`. The tab that is open first stays the one of today: `stdout`, or `stderr` if only that has something, and `command` if neither has.

The tab `command` lists what ran, in order:

```
1  cmd_run   as root   exit code 0   0.1 s
   systemctl restart nginx
   > script

2  write /etc/nginx/nginx.conf   as root   mode 0644   owner root
```

- For `cmd.run`, the line is the command itself, with its arguments quoted for a shell, and the directory if one was given.
- For the others it is the name of the script and its arguments. The text of the script is folded below. For `cmd.sh`, `cmd.query`, `cmd.ensure` and `cmd.raw` it is open from the start, as it is the text of the course.
- Variables appear by name, and the standard input by its size.
- A file that is written, or read, appears by its path. What changed in it is in the diff, as today.

The content of the tab is fetched when the row is opened, from `/runs/{id}/commands/{event}`, and not sent with the live events: the page of a long run would carry every script. The server looks for the `exec` events of that task between the start and the end of the operation, and for their scripts. This also works for a command that failed, and after a browser connects again.

Scripts that clean up at the end of a run appear as a row of their own, `cleaning up`, because they run after their operation has ended.

In a simulation the tab shows the scripts that looked, which did run. It does not show those that would make the change.

## 5. The API

`GET /api/v1/runs/{id}/events` gives the events as they are, so programs get the new fields and the new event without a new address. The manual describes both.

## 6. Threat model

| Threat | What is done | What remains |
| --- | --- | --- |
| A secret is in an argument or in the text of a script | Both go through the redactor before any sink, as the output does. Arguments are masked before they are quoted | A secret that the course changed first (encoded, cut) is not recognised, nor is one shorter than 4 bytes: as in the output today |
| A secret is in a variable or on the standard input, where operations put passwords | Only the names of the variables and the size of the input are recorded | |
| Somebody wrote a password in a script in Git | It is not known to be a secret, and the page shows it | Whoever may see the run can read it, also without access to the repository. The manual says so |
| More people see the text of the courses | The same right as for the output: whoever may see the run | As above |
| A script holds HTML or control characters | Escaped and made visible, as the output is | |
| Somebody asks for the commands of a run of another account, or that they may not see | The query names the account, and checks the right of the person, as for the events | |
| The database grows | Each script once per run; events are deleted after the time that the server sets, and their scripts with them | A course with thousands of different scripts of its own |
| A host changes what it is said to have run | It cannot: the events are written by the controller, from what it sent | A host that was taken over can do something else than it was told |

## 7. Tests

1. `exec` has the arguments, the names of the variables and the size of the input; never a value of a variable, nor the input.
2. A secret in an argument that holds a quote is masked, in the event and on the page.
3. A script that runs on ten hosts leaves one `script` event, before the first `exec`, also with hosts in parallel; a resumed run leaves it again.
4. The page: one script, the three of `cmd.ensure`, a command that fails, one that printed nothing, a simulation, a clean-up, a run that is resumed, a run from before this change (no tab), and events that were deleted.
5. The rights and the account, as for the events.
6. In a browser: the + opens the tab, by mouse and by keyboard, and the texts are escaped.
7. `make lab`, as `internal/remote` or its callers change.

The manual, the README, the JSON Schema of the events and the table of §11 of the core specification change with it.

## 8. Decided

1. The tab shows everything that ran on the host, also the scripts of sidera's own operations, folded; not only the commands of `cmd`.
2. Values of variables and the standard input are never recorded, only names and size.
3. Whoever may see a run may see its commands: no new right.
4. The events file of the command line gets the same data.
5. Runs from before this change have no tab, as the data was never recorded.

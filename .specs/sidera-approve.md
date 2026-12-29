# A course that waits for a person

Status: **done** (approved on 2026-12-29, with the points at the end). Backlog B-47. Core engine §7 and §12; [sidera-durability.md](sidera-durability.md); [sidera-serve.md](sidera-serve.md).

## 1. Purpose

Some steps should not happen until a person has looked: switching the primary of a database, or going on from the first host to the other fifty. The course says where:

```python
def main(ctx):
    first, rest = ctx.fleet.group("web-first"), ctx.fleet.group("web-rest")
    parallel(first, upgrade)
    approve("web-first runs %s. Upgrade the other %d hosts?" % (ctx.params.version, len(rest)))
    parallel(rest, upgrade)
```

It stands in the course, and not in a handler of the program that runs it, so that whoever reads the course or its logbook sees it.

Not here: several approvals for one step; questions with other answers than yes and no; answers by e-mail or chat (B-65 can tell people that a run waits); a flag that answers yes to everything beforehand.

## 2. The builtin

`approve(message, timeout = "24h", second_person = False)`

| | |
| --- | --- |
| `message` | What the person is asked; up to 1000 characters, with secrets masked |
| `timeout` | How long the run waits, from one minute to 30 days |
| `second_person` | The answer must come from another person than the one who asked for the run |
| returns | A record: `by`, the name of who approved, and `comment`, what they wrote |
| fails | `approval_refused`, with the name and the comment; `approval_timeout`, if nobody answered |

`attempt` catches both failures, so that a course can put things back.

**Where it can stand:** in the task of the entry function, while no other task runs. Inside `parallel`, `serial` or `spawn`, or before every future is joined, it fails with an error that says so. The run can then stop cleanly while it waits, and one question at a time is open.

An approval is a step, recorded like an operation. A resumed run does not ask again.

## 3. While it waits

| Where | What happens |
| --- | --- |
| On a terminal | sidera asks there, `[y/N]` and a comment. The process stays, and keeps the leases on its hosts |
| No terminal, with a state store | The run ends as interrupted (exit status 4), and prints how to go on: `sidera course resume RUN_ID --approve`, or `--refuse`, with `--comment TEXT` |
| No terminal and no state store | The step fails, and says that nobody can answer |
| `sidera serve` | The process ends and its place on the worker is free. The run has a new state, **waiting** |
| `pkg/engine` | `Run.Approve`, a function of the program that runs the course, answers; without one, as without a terminal |

When the process ends, its leases on the hosts are released, so another run can change them in the meantime. What the course read before the question is as old as the wait: a course that waits long looks again after it. The manual says both.

The time of waiting does not count towards the deadline of the run.

`simulate` does not ask: it shows the question as a step that would wait, and goes on. The record that it gives is unknown, as other values of a simulation are. In `course test`, an approval is given unless the test sets another answer with `mock.op("approve", ...)`.

## 4. In `sidera serve`

- The page of the run shows the question, who asked for the run, until when it waits, and what the run did so far, with *Approve*, *Refuse* and a comment. The list of runs can show only those that wait, and the first page says how many wait for the reader.
- **Who may answer:** somebody with the role `approver` on the voyage, or on its project or the account. That role approves commits today, and now says yes to a step of a run too. An operator without it cannot answer.
- With `second_person`, the one who asked for the run cannot answer, whatever their roles. On a terminal and with `course resume` it fails, because the command line does not know who sits there.
- **Programs cannot answer.** They see in the API that a run waits, with its question.
- An answer puts the run back in the queue, and a worker resumes it, at the commit that it had. It checks the rights of the one who asked for the run, as always, and of the one who answered.
- When the time is up, a worker resumes the run with `approval_timeout`.
- A run that waits can be cancelled. The limit on restarts after lost workers does not count waits.
- The audit log has the answer: who, which run, which question, the comment.
- A run that waits is not over: a schedule (`sidera-serve-schedules.md`) leaves its times out until then.

What building it settled:

- To answer takes seeing the run too. The role `approver` on a project alone does not show it: its holder also needs to see the fleet.
- Whoever resumed the run counts as one who asked for it, beside the one who asked first.
- If the one who answered has lost the role before the worker takes the run, the run waits again with the same question. Once the course has the answer, their role no longer matters.
- A run keeps the hosts of a fleet in the database as they were when it began, in the table and not only on its worker, so that another worker can go on with it.
- A run goes on only with the version of sidera that began it, as every resumed run: answer those that wait before an upgrade.

## 5. Threat model

| Threat | Mitigation | What remains |
| --- | --- | --- |
| Somebody approves what they did not see | The answer names the question (run and step); one for a question that is no longer open is refused | A person who does not read |
| A course asks something harmless and does something else | The course is reviewed and approved as a commit; the run keeps that commit while it waits | A reviewer who does not read |
| Somebody approves their own run | `second_person` | It is off unless the course asks for it; one person with two accounts |
| Text of a host in the question attacks the browser or the terminal of the approver | It is shown as text, with control characters made visible, as events are | A text that misleads |
| A secret in the question | The redactor masks it before it leaves the process | As for all output |
| Somebody loses their role between the answer and the resumed run | The worker checks it again; the run then waits again | |
| The web process is taken over | None beyond `sidera-serve.md` §8: it can answer in the name of others | As there |
| A run waits for ever | `timeout`, 30 days at most | |
| Hosts change while the run waits | Documented; the leases are taken again before the next operation | The course has to look again |

## 6. Tests

- The language: arguments, places where it is refused, `attempt`, simulation, `course test`; both state stores.
- A run that waits, ends, and is resumed with yes, no and no answer, by another process; nothing before the question runs twice.
- Workers killed right before the question is recorded, while it is open and right after the answer: it is answered once.
- Rights: every role, a program, the one who asked with `second_person`, a role that is lost after the answer.
- The page in a real browser; a question with HTML and terminal codes.

## 7. Steps

1. The builtin, the command line and the library; the manual and the texts for the editor.
2. `sidera serve`: the state, the page, the role, the API.

## 8. Approved

1. It is allowed only in the main task, while nothing else runs.
2. In `sidera serve` the run ends while it waits and releases its hosts.
3. The role `approver` answers; programs cannot.
4. `second_person` is off unless the course sets it.

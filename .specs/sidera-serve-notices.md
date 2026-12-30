# Notices of `sidera serve`

Status: **draft** of 2026-12-30, for approval: section 10 has the decisions. Backlog B-65. An addition to [sidera-serve.md](sidera-serve.md), after [sidera-serve-schedules.md](sidera-serve-schedules.md) and [sidera-approve.md](sidera-approve.md).

## 1. Purpose

Today somebody has to look at the pages to learn that the backup of last night failed, or that a run has waited since noon for a yes. With voyages at set times and courses that ask, nobody is there when it happens. The server tells people instead, by e-mail or in a chat, with a link to the page.

Not here:

- Answers by e-mail or chat: a notice has a link, and the answer is given on the page, by somebody who signed in.
- Settings of each person. The server knows no e-mail addresses of people, and a team has a list or a channel.
- Notices from a course. One that wants to say something calls the address itself.
- A notice that sidera itself does not run: it cannot send it. The monitoring of the machines does that, and silence is no proof that all is well.
- Texts that people change, SMS, and channels of Microsoft Teams, which want a format of their own.

## 2. Two parts

**A channel** is a way out: a mail server, or the address of a webhook. It is in the configuration of the workers, with its secret. Whoever administers the machine writes it.

**A rule** says what goes where: for this voyage, tell this channel when a run fails. It is in the database, and an administrator makes it in the pages, from the channels that there are.

Nobody types an address of a webhook into a page. The addresses that chat systems give are secrets themselves, and a server that calls any address typed in a page can be turned on the network behind it. This is the reasoning of the allowed plugins (`sidera-serve.md` §6).

## 3. Channels

```yaml
channels:
  - name: mail
    kind: smtp
    server: smtp.example.org:587            # STARTTLS; port 465 is TLS from the start
    user: sidera
    password: file:/etc/sidera/worker/smtp  # env: or file:, never the value
    from: sidera@example.org
    domains: [example.org]                  # where mail may go
  - name: ops-chat
    kind: slack                             # Slack, and what takes the same: Mattermost, Rocket.Chat
    url: file:/etc/sidera/worker/ops-chat   # env: or file:, as the address is a secret
  - name: tickets
    kind: webhook
    url: https://tickets.example.org/hooks/sidera
    secret: file:/etc/sidera/worker/tickets # signs each message
```

- All workers have the same list. Each tells the database the names, kinds and domains of its channels when it starts, so that the pages can offer them; never an address or a secret.
- A worker that lacks a channel leaves its notices to the others.
- Connections use TLS, and the certificate is checked. `ca: FILE` adds an authority of the house. There is no way to turn this off.
- In development mode there is one channel, `log`: the message goes to the log of the server, to see what would be sent.

## 4. Rules

A rule belongs to a voyage, to a project or to the whole account, and has the events, the channel and, for e-mail, up to 10 addresses. Those above a voyage count for it too. If several rules lead to the same place, it gets one message.

| Event | When | On by default in a new rule |
| --- | --- | --- |
| `failed` | A run failed, ran out of time, or was refused when it was to start | Yes |
| `stopped` | A run was interrupted, and a person has to resume it or give it up | Yes |
| `waiting` | A run waits for an approval; and once more when a quarter of the time is left | Yes |
| `recovered` | An application succeeded, after the one before it did not | Yes |
| `left out` | A time of a schedule passed without a run, but for one that was still going on | Yes |
| `commit` | A new commit of a project waits for approval. For rules of a project or the account | Yes |
| `drift` | A simulation found something to change | No |
| `succeeded` | Any run that succeeded | No |

A run that a person cancelled tells nobody.

**Not too many.** For one voyage, one event and one place there is one message an hour at most. The next one says how many there were in between. `waiting` and `stopped` are never held back, since each needs somebody.

## 5. What a message says

```
Subject: [sidera] nightly-backup failed

The voyage nightly-backup failed.

Run        1482, apply
Asked by   schedule "every night" (program backups)
Started    2027-01-04 02:30 CET
Ended      2027-01-04 02:41 CET

https://sidera.example.org/runs/1482
```

It has the names of the voyage, the project, the schedule and of who asked, the event, the times and the link. It has **no** error, no question of an approval, no parameters and no hosts. These can hold a secret that the redactor does not know, or text that a host chose. Besides, whoever reads the channel may not have the right to see the run. The page shows them to those who have it.

The times are in the time zone of the schedule, or else in UTC.

**E-mail** is plain text, with `Auto-Submitted: auto-generated`, so that nobody's absence note answers it.

**Slack** gets the same lines as text. The characters that have a meaning there (`&`, `<`, `>`) are escaped, so a voyage named `<!channel>` calls nobody.

**A webhook** gets JSON over `POST`, whose schema is part of the API's documentation:

```json
{"version": 1, "event": "failed", "at": "2027-01-04T01:41:07Z", "held": 0,
 "voyage": {"id": 12, "name": "nightly-backup"},
 "run": {"id": 1482, "mode": "apply", "state": "failed", "asked_by": "backups", "schedule": "every night"},
 "url": "https://sidera.example.org/runs/1482"}
```

It is signed as [Standard Webhooks](https://www.standardwebhooks.com) says: `webhook-id`, `webhook-timestamp` and `webhook-signature`, an HMAC with SHA-256 of all three parts. The receiver can check who sent it, refuse an old one, and know one that comes twice by its `webhook-id`.

## 6. How it is sent

1. The transaction that ends a run, lets it wait, leaves out a time or finds a commit also writes the notices, one for each place. So a notice is neither lost when a worker dies, nor sent for something that did not happen.
2. Workers look for notices that are due, every few seconds, and take one at a time, passing over those that another has. They send outside of the transaction, and note the result.
3. If it fails, it is tried again after 1, 5, 15 and 60 minutes, then every hour, until 24 hours are over. It is then given up.

A worker that dies after it sent and before it noted that leads to a second message: at least once, never silently none. The `webhook-id` and the `Message-ID` stay the same.

A connection has 10 seconds. Redirects are not followed, and of an answer only the status is read. Sending has its own workers, two at a time, so a slow mail server does not keep runs waiting.

Notices are deleted after 30 days.

## 7. The pages

- The pages of a voyage and of a project list their rules, and those from above that count for them. The page of the account has its own.
- An administrator adds, changes and removes rules, and can send a test message to one.
- Each rule shows the last message, and if it failed, why, in words of ours: "the mail server refused the password", not what the server answered.
- The first page tells administrators about notices that were given up in the last day.
- A rule whose channel is no longer in any configuration says so.

The audit log has each change of a rule and each test, with who did it. Messages themselves are not in it.

The API does not have rules or notices. Its documentation has the message of webhooks.

## 8. Threat model

| Threat | Mitigation | What remains |
| --- | --- | --- |
| The server is made to call addresses inside the network | Addresses are in the file of the worker only; no redirects; what comes back is not shown | Whoever writes that file, who has the machine anyway |
| The address or the secret of a channel leaks | They are read from a file or the environment, stay on the workers, and pass through the redactor before any log | Whoever takes over a worker has them |
| The web process is taken over and mails anybody | Only the domains of the channel, 10 addresses a rule, texts that are ours | Messages to people of the house |
| Whoever writes to the database sends messages | The same limits; the text is made by the worker from the run and not stored | As above; `sidera-serve.md` §8 |
| A message tells more than its reader may know | No error, question, parameters or hosts | Names of voyages, projects and people, and that something failed. An administrator chooses the place |
| The name of a voyage adds a header, an address or a link to a message | Control characters are refused in names, and encoded in headers; escaped for Slack | A misleading name |
| Somebody forges a message to a webhook | The signature, with its time | `slack` has none: its address is the secret |
| A forged mail leads people to a false page | Mail goes through the server of the house, which can sign it (DKIM); a notice never asks for a password | People who click. Open sidera from a bookmark |
| A voyage that fails every minute floods a channel | One message an hour for each voyage, event and place; the next one has the number | |
| A dead channel fills the table, or keeps runs waiting | Given up after 24 hours, deleted after 30 days; sending is apart from runs | |
| A notice does not come, and nobody notices | Shown at the rule and on the first page; a test message | Somebody has to look. It is no monitoring of sidera |

## 9. Tests

- The events: a table of every way that a run ends, waits or is left out, with what is told and what is not; a run that was cancelled tells nobody.
- Workers killed right before and after a message is sent: it is sent once or twice, with the same ID, and never not at all.
- A mail server and a webhook of the tests that refuse, hang, answer slowly, redirect, or show a false certificate; the times of the retries.
- Names with line breaks, `<!channel>`, `%0a`, right-to-left marks and other scripts, in each kind of message; a fuzz target for the subject and the addresses.
- The signature is checked with the examples of Standard Webhooks.
- Rights: the table of roles in `sidera-serve.md` §9 gets the actions on rules.
- A secret in the error of a failed run is in no message and no row of the table.
- In a real browser: add a rule, send a test, see that it failed and why.
- By hand, once: a real mail server in a container, and Mattermost.
- The soak gets a webhook that fails at random: each event that should be told arrives.

It needs no new dependency: `net/smtp`, `net/mail`, `mime` and `net/http` of the standard library. The version of the tables grows by one, so the web processes and the workers are upgraded together.

## 10. To decide

1. Channels, with their addresses and secrets, are in the configuration of the workers. A new one takes an administrator of the machine and a restart, not a page.
2. Messages have names, times and a link, and leave out errors, questions, parameters and hosts.
3. Only administrators make rules, as with voyages and schedules.
4. One message an hour for each voyage, event and place, but for those that wait for a person.
5. E-mail, Slack and what is like it, and signed webhooks. Microsoft Teams later, if somebody needs it.

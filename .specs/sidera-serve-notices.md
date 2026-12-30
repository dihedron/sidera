# Notices of `sidera serve`

Status: approved on 2026-12-30, with the decisions of section 11, and built the same day. What building it changed is in section 12. Backlog B-65. An addition to [sidera-serve.md](sidera-serve.md), after [sidera-serve-schedules.md](sidera-serve-schedules.md) and [sidera-approve.md](sidera-approve.md).

## 1. Purpose

Today somebody has to look at the pages to learn that the backup of last night failed, or that a run has waited since noon for a yes. With voyages at set times and courses that ask, nobody is there when it happens. The server tells people instead, by e-mail or in a chat, with a link to the page.

Not here:

- Answers by e-mail or chat: a notice has a link, and the answer is given on the page, by somebody who signed in.
- Settings of each person. The server knows no e-mail addresses of people, and a team has a list or a channel.
- Notices from a course. One that wants to say something calls the address itself.
- A notice that sidera itself does not run: it cannot send it. The monitoring of the machines does that, and silence is no proof that all is well.
- Texts that people change.

Microsoft Teams, SMS, PagerDuty and the like are not built in: each can be a plugin (section 4).

## 2. Two parts

**A channel** is a way out: a mail server, or the address of a webhook. Its **kind** says how it sends: three kinds are built in, and plugins bring others. It is in the configuration of the workers, with its secret. Whoever administers the machine writes it.

**A rule** says what goes where: for this voyage, tell this channel when a run fails. It is in the database, and an administrator makes it in the pages, from the channels that there are.

Nobody types an address of a webhook into a page. The addresses that chat systems give are secrets themselves, and a server that calls any address typed in a page can be turned on the network behind it. This is the reasoning of the allowed plugins (`sidera-serve.md` §6).

## 3. Channels

```yaml
channels:
  - name: mail
    kind: smtp
    settings:
      server: smtp.example.org:587            # STARTTLS; port 465 is TLS from the start
      user: sidera
      password: file:/etc/sidera/worker/smtp  # env: or file:, never the value
      from: sidera@example.org
      domains: [example.org]                  # where mail may go
  - name: ops-chat
    kind: slack                               # Slack, and what takes the same: Mattermost, Rocket.Chat
    settings:
      url: file:/etc/sidera/worker/ops-chat   # env: or file:, as the address is a secret
  - name: tickets
    kind: webhook
    settings:
      url: https://tickets.example.org/hooks/sidera
      secret: file:/etc/sidera/worker/tickets # signs each message
  - name: on-call
    kind: teams
    plugin: teams 0.1.0                       # one of plugins, below
    settings:
      url: file:/etc/sidera/worker/teams

plugins:                                      # that may start, as today
  - {name: teams, version: 0.1.0, sha256: 5f2c...}
```

- Each kind has a schema of its settings, built in or not. The worker checks them when it starts, and does not start with one that is unknown, missing or of the wrong type. A setting typed secret must be a reference to `env:` or `file:`.
- All workers have the same list. Each tells the database the names, kinds and domains of its channels when it starts, so that the pages can offer them; never an address or a secret.
- A worker that lacks a channel leaves its notices to the others.
- The built-in kinds use TLS, and check the certificate. Their setting `ca: FILE` adds an authority of the house. There is no way to turn this off.
- In development mode there is one channel, `log`: the message goes to the log of the server, to see what would be sent.

## 4. Kinds from plugins

A plugin can bring kinds of channels, as it can bring operations, hosts or secrets. The built-in kinds are written against the same Go interface, without a process of their own, so nothing about them is special but `smtp`, whose rules have addresses.

**What the plugin does** is one thing: it takes a notice and the settings of a channel, sends it, and says whether that worked. **What the server keeps** is all the rest: which events lead to which channel, rights, the limit of one an hour, the table of notices, retries, IDs, deadlines and what the pages show. A plugin cannot get these wrong, and its author does not write them.

### The protocol

A fourth optional service, next to `FleetSource` and `SecretSource`:

```proto
// Notifier is implemented by plugins whose manifest lists channels.
service Notifier {
  // Send sends one notice, once: the server repeats it if it fails.
  rpc Send(SendRequest) returns (SendResponse);
}

message Channel {        // Manifest.channels = 9, repeated
  string kind = 1;       // such as "teams"
  string doc = 2;
  Schema settings = 3;
}

message SendRequest {
  string kind = 1;
  Map settings = 2;
  map<string, bytes> secrets = 3;
  Notice notice = 4;
}

message SendResponse {
  Error error = 1;
}
```

`Notice` has the fields of the webhook's JSON (section 6), the ID, whether it is a test, and the subject and the text that are ready to use. A simple plugin sends the text; one for a system with cards or severities uses the fields. Nothing else goes to a plugin: what a webhook may not know, it does not get.

A plugin keeps no state between two calls. A notice may come twice, with the same ID; a system that can tell duplicates apart should be given that ID.

### The SDK

```go
sdk.Serve(&sdk.Plugin{
    Name: "teams", Version: "0.1.0", Sidera: "[0.25.0,)",
    Channels: []sdk.Channel{
        sdk.ChannelOf[settings]{Kind: "teams", Doc: "...", Send: send},
    },
})

func send(ctx context.Context, s settings, n sdk.Notice) error
```

Errors are `sdk.Error` values with a kind. The page shows a sentence of ours for `unavailable`, `permission`, `not_found`, `invalid_argument` and `timeout`, and "the plugin failed" for any other. The plugin's own text goes to the log of the worker only, through the redactor. All are tried again alike.

`sdktest` gets a check of notifiers: it sends every event, a test, a notice twice, and names made to break the format, against a server of the author's test. It looks that the deadline is kept, and that no error has a secret of the settings.

### Its life on the worker

- The channel names the plugin and its version, which must be in `plugins:` with its hash. The worker starts it from its plugin directory, or copies it there from the package of the operating system (`sidera-plugin-packages.md`) if the hash is the one listed.
- A worker runs one process for each plugin that its channels name, from its start to its end. It is apart from the processes that runs start, and no project has a say in it. A project needs no such plugin in its `sidera.lock`.
- The worker does not start if a plugin is missing, has another hash, or lacks the kind. That is found at the restart, and not at the first failure at night.
- A plugin that dies is started again at the next notice, and what it was sending counts as failed. One that does not answer within 10 seconds is killed.
- It gets no environment. `Executor` and `Events` refuse its calls, so it reaches no host. A plugin that also has settings of its own (`Config`) with a required one cannot bring channels.

A plugin is released like the others: signed archives, `.deb` and `.rpm`.

## 5. Rules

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

## 6. What a message says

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

**Slack** gets the same lines as text, the facts in a block of code. The characters that have a meaning there (`&`, `<`, `>`) are escaped, so a voyage named `<!channel>` calls nobody.

**A plugin** gets the names as they are, and has to escape them as its system wants; `sdktest` tries that.

**A webhook** gets JSON over `POST`, whose schema is part of the API's documentation:

```json
{"version": 1, "event": "failed", "at": "2027-01-04T01:41:07Z", "held": 0,
 "voyage": {"id": 12, "name": "nightly-backup"},
 "project": {"id": 3, "name": "backups"}, "schedule": "every night",
 "run": {"id": 1482, "mode": "apply", "state": "failed", "asked_by": "backups",
         "started": "2027-01-04T01:30:00Z", "ended": "2027-01-04T01:41:07Z"},
 "url": "https://sidera.example.org/runs/1482"}
```

It is signed as [Standard Webhooks](https://www.standardwebhooks.com) says: `webhook-id`, `webhook-timestamp` and `webhook-signature`, an HMAC with SHA-256 of all three parts. The receiver can check who sent it, refuse an old one, and know one that comes twice by its `webhook-id`.

## 7. How it is sent

1. The transaction that ends a run, lets it wait, leaves out a time or finds a commit also writes the notices, one for each place. So a notice is neither lost when a worker dies, nor sent for something that did not happen.
2. Workers look for notices that are due, every few seconds, and take one at a time, passing over those that another has. They send outside of the transaction, and note the result.
3. If it fails, it is tried again after 1, 5, 15 and 60 minutes, then every hour, until 24 hours are over. It is then given up.

A worker that dies after it sent and before it noted that leads to a second message: at least once, never silently none. The `webhook-id` and the `Message-ID` stay the same.

A notice has 10 seconds. The built-in kinds follow no redirects, and read only the status of an answer. Sending has its own workers, two at a time, so a slow mail server does not keep runs waiting.

Notices are deleted after 30 days.

## 8. The pages

- The pages of a voyage and of a project list their rules, and those from above that count for them. The page of the account has its own.
- An administrator adds, changes and removes rules, and can send a test message to one.
- Each rule shows the last message, and if it failed, why, in words of ours: "the mail server refused the password", not what the server or a plugin answered.
- The first page tells administrators about notices that were given up in the last day.
- A rule whose channel is no longer in any configuration says so.

The audit log has each change of a rule and each test, with who did it. Messages themselves are not in it.

The API does not have rules or notices. Its documentation has the message of webhooks.

## 9. Threat model

| Threat | Mitigation | What remains |
| --- | --- | --- |
| The server is made to call addresses inside the network | Addresses are in the file of the worker only; the built-in kinds follow no redirects; what comes back is not shown | Whoever writes that file, who has the machine anyway |
| The address or the secret of a channel leaks | They are read from a file or the environment, stay on the workers, and pass through the redactor before any log | Whoever takes over a worker has them |
| The web process is taken over and mails anybody | Only the domains of the channel, 10 addresses a rule, texts that are ours | Messages to people of the house |
| Whoever writes to the database sends messages | The same limits; the text is made by the worker from the run and not stored | As above; `sidera-serve.md` §8 |
| A plugin is hostile, or its release was tampered with | It starts only if an administrator of the machine listed its name, version and hash; no environment, no host, only the settings of its own channels; its errors are not shown in the pages | It runs as the user of the worker, as the plugins of runs do, and can read what that user can, `state.key` included. Who lists a plugin trusts it with the worker |
| A plugin hangs, crashes or uses up memory | Killed after 10 seconds, started again; sending is apart from runs; the notice is tried again | It can use up the memory of the machine: limit the service with systemd |
| A plugin sends what a name holds as markup | Control characters are refused in names; `sdktest` tries hostile names | A plugin whose author did not run it |
| A message tells more than its reader may know | No error, question, parameters or hosts | Names of voyages, projects and people, and that something failed. An administrator chooses the place |
| The name of a voyage adds a header, an address or a link to a message | Control characters are refused in names, and encoded in headers; escaped for Slack | A misleading name |
| Somebody forges a message to a webhook | The signature, with its time | `slack` has none: its address is the secret |
| A forged mail leads people to a false page | Mail goes through the server of the house, which can sign it (DKIM); a notice never asks for a password | People who click. Open sidera from a bookmark |
| A voyage that fails every minute floods a channel | One message an hour for each voyage, event and place; the next one has the number | |
| A dead channel fills the table, or keeps runs waiting | Given up after 24 hours, deleted after 30 days; sending is apart from runs | |
| A notice does not come, and nobody notices | Shown at the rule and on the first page; a test message | Somebody has to look. It is no monitoring of sidera |

## 10. Tests

- The events: a table of every way that a run ends, waits or is left out, with what is told and what is not; a run that was cancelled tells nobody.
- Workers killed right before and after a message is sent: it is sent once or twice, with the same ID, and never not at all.
- A mail server and a webhook of the tests that refuse, hang, answer slowly, redirect, or show a false certificate; the times of the retries.
- Names with line breaks, `<!channel>`, `%0a`, right-to-left marks and other scripts, in each kind of message; a fuzz target for the subject and the addresses.
- A plugin of the tests that answers, fails with each kind, hangs, dies while it sends, asks for a host, prints its secret, and lacks the kind that the channel names; and one with another hash. Each built-in kind passes the same check of `sdktest` as a plugin.
- The settings of one channel never reach a plugin of another.
- The signature is checked with the examples of Standard Webhooks.
- Rights: the table of roles in `sidera-serve.md` §9 gets the actions on rules.
- A secret in the error of a failed run is in no message and no row of the table.
- In a real browser: add a rule, send a test, see that it failed and why.
- By hand, once: a real mail server in a container, and Mattermost.
- The soak gets a webhook that fails at random: each event that should be told arrives.

The manual gets a chapter, *Sending notices*, in the part on plugins, with a complete example that is built and tested like that of the first plugin.

It needs no new dependency: `net/smtp`, `net/mail`, `mime` and `net/http` of the standard library. The version of the tables grows by one, so the web processes and the workers are upgraded together.

## 11. To decide

1. Channels, with their addresses and secrets, are in the configuration of the workers. A new one takes an administrator of the machine and a restart, not a page.
2. Kinds of channels come from plugins too, over a new service of the plugin protocol. The plugin only sends; the server keeps rules, limits, retries and rights.
3. E-mail, Slack and what is like it, and signed webhooks are built in, so that a server can tell people without any plugin. Microsoft Teams is the first plugin, in a repository of its own, after this is released: it proves the interface on a real system.
4. For kinds of plugins the place is in the settings of the channel, and a rule has no addresses. Two rooms are two channels. Only e-mail has addresses in its rules.
5. Messages have names, times and a link, and leave out errors, questions, parameters and hosts. This holds for plugins as well.
6. Only administrators make rules, as with voyages and schedules.
7. One message an hour for each voyage, event and place, but for those that wait for a person.

## 12. What building it settled

- `schedule` is a field of the notice and not of its run: a time that was left out has no run.
- The built-in kinds have one more kind of error, `certificate`, with a sentence of its own.
- The secret of a webhook is 24 to 64 bytes in base64, with or without `whsec_` before it, as Standard Webhooks wants. Its address starts with `https://`.
- Each address of a rule gets a mail of its own, so that one that is refused does not hold up the others.
- `sdktest` checks that a server that does not answer leads to `timeout`. It cannot see whether the plugin itself or the server ended the call: the server kills a plugin that goes on.
- A rule above a voyage is shown to whoever sees the voyage, with its addresses. If they may not see the project, it is called "its project", without its name.
- openapi-ui does not know `webhooks:` of OpenAPI 3.1. The message is a schema, `Notice`, and the description of the API says when it is sent. A test receives a real message and holds it against the schema.
- The example plugin of the manual, `docs/example/notifier`, sends to ntfy.

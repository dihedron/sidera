# sidera serve: fleets, courses and rights in a web application

- **Status:** Approved, 2026-12-27
- **Backlog:** B-45 (this), B-46 (signing in with LDAP, OpenID Connect and SAML)
- **Needs:** sidera as a library (`sidera-library.md`), runs that can be resumed (`sidera-durability.md`), PostgreSQL

## 1. Goal

`sidera serve` is a web application in the binary that people already have. In it they keep fleets, take courses from Git, tie a course to the fleets it may run on, start runs and follow them, and decide who can do what.

A server is cheap: one binary and a PostgreSQL. An organisation can run one, or one for each team or site, so that no central node reaches every host.

Decided on 2026-12-27:

| Question | Decision |
| --- | --- |
| Where courses live | In Git, pinned to a commit. The server reads from Git and never writes to it |
| What a course tied to a fleet is called | A voyage |
| Packaging | The same binary and repository as the command line: `sidera serve` |
| State | PostgreSQL only, and every run is durable |
| Small installations | A development mode (section 7): one process, local users, no high availability |
| Several organisations in one server | Later. Every table has the column `account` from the start |

## 2. What stays out

- Editing courses in the browser, and keeping passwords or keys in the database: secrets stay references (`env:`, `file:`, `vault:`, `sops:`).
- Keeping hosts converged. The server starts the runs that people ask for. Starting one at a given time is a possible later step.
- Several accounts in one server. Section 5 says what is prepared for it.

## 3. Words

| Word | What it is |
| --- | --- |
| **project** | A Git repository with courses, its `sidera.yaml` and its `sidera.lock` |
| **course** | An entry module and function of a project, at an approved commit |
| **fleet** | A collection of hosts and groups with their variables, or a fleet source: a file of a project, or a plugin |
| **voyage** | A course tied to a fleet, with values for some of its parameters and an optional limit. It is what people run |
| **run** | One execution of a voyage, as today: `run_id`, events, logbook |

## 4. Design

### 4.1 Two roles of one binary

```
browser ──HTTPS──> web ──> PostgreSQL <── worker ──> child: the run ──SSH──> hosts
```

- **web** serves pages and the API, checks rights, and writes requests to the database. It has no SSH key, no plugin and no `state.key`, and never runs Starlark.
- **worker** takes requests from the database, one row at a time (`FOR UPDATE SKIP LOCKED`), and starts a child process for each run. It also fetches projects and reads what courses declare, in a child too.
- `sidera serve` starts both. `sidera serve --role web` and `--role worker` start one, so that they can have different users, machines and database users. Several of each can run at once: that is the high availability, and it needs nothing but PostgreSQL.

### 4.2 A run is a child process

The worker starts its own binary for each run, as the command line would: the same code path, the same exit statuses, events as JSON on the standard output. So a run that uses up its memory, or a plugin that hangs, ends alone; a course runs with the rights of the worker and not of the web process; and to cancel is to close its standard input, on which it stops within 30 seconds or is killed, and leaves a run that can be resumed. A child gets its run, the database and `state.key` on that input, never as arguments.

The worker writes the events to the database as they come, already redacted by the child. The files of a run, in `.sidera/serve` of its project, are deleted once its end is stored.

If a worker dies, the input of its children ends, so they stop too. A worker holds an advisory lock for as long as it lives, and each run names its worker: another one sees that the lock is free and resumes the run, up to four times, as the run may be what ends its workers. The worker chooses the `run_id` and stores it before the child starts, so a run is never begun twice. A worker that is stopped leaves its runs in the same way, to the next one. If operations were in flight that are not safe to repeat, the run waits for a person, who sees them and decides, as `--rerun-inflight` asks today. Masked parameters are asked again.

The command line has what this takes (`sidera-library.md`):

- a fleet as data: `--fleet FILE.json`, hosts, groups and variables, read strictly and never evaluated;
- `course show FILE -o json`: the parameters of a course with their types, defaults, values and texts, and the versions, plugins and tools that its modules ask for.

### 4.3 Projects and approval

- An administrator registers a project once: the URL of its repository and a branch. The worker fetches the branch, with the Git credentials of its machine, as modules are fetched (`sidera-git-modules.md`), and checks it out at a full commit. The database never holds those credentials.
- The worker looks for new commits every five minutes, unless set otherwise, and when somebody presses "check now". Webhooks may come later: they need a server that the Git host can reach.
- A new commit is a **proposal**: the page shows what changed since the approved one and whether the courses of its voyages load, as `course preflight` checks them. That runs nothing on a host, and starts plugins only to describe their operations. Somebody with the right approves it, and voyages use it from then on. It is refused if another commit has been approved since they opened the page. To go back is to approve an older commit again. That the approver be another person than the author waits for B-46: a commit names its author by e-mail address, local users have none, and an author can write any.
- Approval is on unless an administrator turns it off for a project whose changes are reviewed elsewhere, such as in GitHub or GitLab. The newest commit of the branch is then approved as it is found, and the audit log says so.
- A run uses the full hash of the commit that was approved when somebody asked for it, and records it, so a branch that is rewritten changes nothing; resumed, it uses the same. A simulation can be applied while its commit is the approved one.
- A fleet has one home. One from Git is a file of a project, follows its commits and is read-only in the browser. One made in the browser lives in the database. To change the home of a fleet is to make a new one.
- Only plugins that an administrator allowed, by name, version and hash, start. A `sidera.lock` that names another is refused. The list is in the configuration of the worker (section 6). In development mode, those start that somebody installed on the machine.

### 4.4 The browser

- Pages are made on the server with `html/template`; [htmx](https://htmx.org) swaps the parts that change, and live events come over server-sent events, with htmx's extension for them. htmx, its extension and our styles are files embedded in the binary, at a pinned version with a checksum that a test verifies: no other framework, no build step for them, nothing loaded from elsewhere. Handlers answer with a whole page, or with a part of it when htmx asks (`HX-Request`), from the same templates.
- The form that starts a voyage is made from the `PARAMS` of its course, which the web process asks a worker for through the table `courses`. `simulate` is the first button, and the page of a simulation has a button that applies the same parameters and says how many changes were predicted.
- Every page links to the source of the version that runs, as AGPL-3.0 §13 asks of whoever changes the server.
- The pages work with a keyboard and a screen reader (WCAG 2.2 AA).
- What pages do, an API under `/api/v1` does too, with the same checks. It comes with the tokens for programs (step 5): until then nothing but the pages could use it.

### 4.5 Who can do what

A role is granted to a user or a group on a project, a fleet, a voyage or the whole account. Nothing is allowed unless granted.

| Role | Can |
| --- | --- |
| viewer | See it, its runs and their events |
| operator | Simulate, apply, cancel and resume its voyages |
| fleet manager | Change the hosts, groups and variables of a fleet |
| approver | Approve a commit of a project; answer the question of a run that waits ([sidera-approve.md](sidera-approve.md)) |
| administrator | Grant roles; manage users, projects, voyages and their schedules. The last two take the role on the whole account |

To apply a voyage takes `operator` on the voyage, or on both its project and its fleet. Rights are checked when a request is made and again when the worker takes it. A person who loses a right does not stop a run that has started.

The audit log records who did what, to what, from where and with which result: sign-ins, grants, approvals, changes and requests, refused ones too. The database user of the server can add to it and read it, and cannot change or delete.

### 4.6 Signing in

A provider answers one question: who is this, and in which groups. Roles are ours, granted to its users and groups.

```go
// Provider says who signs in.
type Provider interface {
	Name() string
	// Begin sends the browser to the provider, or shows a form of ours.
	Begin(w http.ResponseWriter, r *http.Request)
	// Finish reads what comes back. It returns ErrDenied for a wrong answer.
	Finish(r *http.Request) (Identity, error)
}
```

An identity is the provider's name and a subject that the provider never gives to somebody else (`sub` of OpenID Connect, `entryUUID` of LDAP), not a display name: an `admin` of an OpenID Connect provider is not the local `admin`. In the same way a group belongs to its provider, so that a grant to `ops` of one gives nothing to `ops` of another.

Local users are the first provider: Argon2id hashes, with the parameters stored beside each hash; a delay that grows with failures, for each account and address. LDAP, OpenID Connect and SAML are B-46. An installation can turn local users off, except for one account for emergencies, whose every use is in the audit log.

A session is a random value in a cookie (`Secure`, `HttpOnly`, `SameSite=Lax`); the database has its hash. It ends after 8 hours, or 30 minutes without use, and when the user is disabled.

## 5. Tables

In the schema `sidera_serve`, apart from the tables of runs:

`users`, `groups`, `members`, `sessions`, `attempts`, `grants`, `projects`, `revisions`, `fleets`, `hosts`, `host_groups`, `voyages`, `schedules`, `runs`, `events`, `courses`, `audit`. PostgreSQL 15 or later.

A run has one row, from the request to its end: queued, running, then succeeded, failed, aborted, interrupted or refused. In between it can be waiting, for the answer of a person. A run whose database does not answer before it starts goes back to queued, and after five starts it waits for a person. To cancel or to resume changes that row, and the audit log says who asked. A run outlives its voyage, and then only a role on the whole account shows it. A parameter whose name marks it as a secret (`*password*`, `*token*` and so on, as for redaction) is refused unless it is a reference.

Every table has `account text NOT NULL`, first in its primary key and in every foreign key, so that a row cannot refer to one of another account. There is one account, `default`, until there are more. The Go functions that read or write a table take the account as an argument, and a test checks that each query names it. Row-level security can then be added without changing a table.

Events are stored by run and number, and are deleted after a time that is set (90 days unless changed). Partitions by month wait until a size asks for them. Runs and the audit log stay longer.

## 6. Command line and configuration

```
sidera serve [--role web|worker] [--config FILE]   # default /etc/sidera/serve.yaml
sidera serve --dev                                 # section 7
```

`serve` is a process command, like `version`: it manages no object. The file holds the address, the certificate and key, the public URL, the database (as `state.url`, `state.password`, `state.key`), the sign-in providers, the number of runs at once, and the SSH identities of the worker. It is strict YAML, like `sidera.yaml`.

```yaml
listen: 0.0.0.0:7433                    # default 127.0.0.1:7433
public_url: https://sidera.example.org  # what people type; needed by the web role
tls:
  certificate: /etc/sidera/web/tls.crt  # read again when it changes
  key: /etc/sidera/web/tls.key
proxy: false                            # a reverse proxy ends TLS in front, and says who asks
state:
  url: postgres://sidera_worker@db.example.org/sidera?sslmode=verify-full
  password: env:SIDERA_DATABASE_PASSWORD # env: or file:, never the value
  key: file:/etc/sidera/worker/state.key # of the workers only
  web_user: sidera_web                  # the database user of the web role, whom the worker gives its rights
directory: /var/lib/sidera              # files of the workers
runs: 4
events: 2160h                           # how long the events of runs are kept; 0s for ever
syslog: /dev/log                        # where the audit log goes too, or none
plugins:                                # that may start; none are allowed unless they are here
  - {name: lxd, version: 0.7.0, sha256: 0a1b...}
```

Without a certificate the server listens on the loopback address only, unless `proxy: true` says that a reverse proxy ends TLS in front of it. The server then takes the address of who asks from the last element of `X-Forwarded-For`, which that proxy adds; without `proxy` it never reads the header.

The first administrator is made with `sidera serve --config FILE --first-user`, which shows the password in the terminal and ends. The server itself never prints a password, since its output goes to a log.

The allowed plugins are in the file of the worker and not in the database: whoever takes over the web process, or can write to the database, cannot add one.

The worker makes and upgrades the tables. The web role does not when it runs alone: it needs no right to change them.

## 7. Development mode

`sidera serve --dev` is for trying it out and for the first days of an installation:

- one process with both roles, on the loopback address, over HTTP;
- local users only. The first start makes the user `admin` and prints a password once, which must be changed at the first sign-in;
- `SIDERA_DATABASE_URL` or `--state` names a PostgreSQL, over a Unix socket if it is on the same machine. It stays required: the same code runs in both modes. The manual has the one command that starts one in a container;
- a project may be a directory of the machine, without Git: its files run as they are, with no approval, and the run records that they had no commit. Production refuses such a project;
- every page says that this is the development mode.

It refuses an address that is not loopback. To go to production is to write the configuration file: the database stays as it is.

## 8. Threat model

| Threat | Mitigation | What remains |
| --- | --- | --- |
| Whoever writes a course runs code on the worker (`local.*`, plugins) and on every host of its fleets | A commit runs only after its approval, by another person if so set; plugins from an allowed list; runs are children of the worker, apart from the web process | An approver who does not read what changed. Without approval, whoever can push to the branch runs code here. A run can read what the worker's user can: use a worker for each group of fleets that must be kept apart |
| The web process is taken over | It has no SSH key, plugin or `state.key`, and its database user cannot read what is sealed to resume runs, or change the audit log | It can make requests in the name of others until it is stopped: the worker checks the rights of the user named, not the user's presence |
| The database is written to by others | What the engine records to resume a run is sealed. Workers take only approved commits, by hash | Whoever writes there can grant roles and approve commits: its access is as good as an administrator's |
| Text of hosts and courses attacks the browser of an operator | `html/template` escapes; a Content-Security-Policy without inline scripts or `eval`; htmx 4 with its extension `hx-csp`, as in veho and ligo: an `hx-` attribute counts only beside the nonce of its page, so text of a host cannot make one work, and Trusted Types keep other scripts from writing HTML; event text is shown as text, with control characters made visible | |
| Requests forged from another site | `http.CrossOriginProtection`, and `SameSite` cookies | |
| Passwords are guessed, or the table of users leaks | Growing delays; Argon2id | Weak passwords of local users: use B-46 in production |
| A secret reaches the database or a page | Redaction in the child, before an event leaves it; secret parameters are references | A secret that a host prints in a form the redactor does not know |
| A parameter of a voyage widens what it does | Types and limits of `PARAMS`; a voyage can fix a value, which then cannot be given | A course that builds commands from free text |
| A Git repository is moved or rewritten | Commits by full hash; an approved one never changes | |
| A commit is made to look harmless | The page shows all the changes with their control characters visible, without the attributes of Git that hide a file, and says so when there are too many to show. Before the approval its modules are loaded, which cannot run anything | The worker fetches the modules that an unapproved commit names, from the address that it names. The author's name proves nothing |
| Two workers do one run | An advisory lock for the run, then the leases on the hosts | |
| A flood of events or of requests fills the database | Limits for each run and each user; events expire | |

## 9. Tests

- Rights: a table of every role, object and action, tried through the pages, with the refusals; the same after a grant is withdrawn between the request and its start.
- A query without its account, and a row that refers to another account, fail.
- Fuzz targets: the fleet as data, the configuration, the forms of parameters.
- Workers killed at random moments in a run, with the chaos tool of `sidera-lab.md` §7 as a base: each run ends once, on one worker.
- Pages in a real browser: sign in, simulate, apply, follow, cancel, resume; a host that prints HTML and terminal codes; keyboard only.
- On the lab: two web processes and two workers behind HAProxy, with the Patroni cluster of the library.

## 10. Steps

Each is a release of its own that can be used:

1. The library (`sidera-library.md`), then `course show` and fleets as data. Useful for the command line too.
2. Development mode: projects, fleets, voyages, simulate and apply, live events, local users, all five roles, the audit log, projects from Git with approval. Done, in 0.16.0, but for the limits on events and their expiry.
3. Production: the two roles apart, several workers, resuming after a crash, TLS, packages with systemd units, the audit log to syslog (B-48). Done, in 0.19.0. Tried on Debian 13 with the package and its units, the database over TLS and two workers: one was killed in the middle of a run, and the other went on two seconds later and repeated nothing. Not tried yet: a replicated PostgreSQL, a load balancer, random failures over hours.
4. B-46: OpenID Connect, then LDAP, then SAML.
5. Tokens for programs, done in 0.22.0; runs at set times (`sidera-serve-schedules.md`), done; notices (`sidera-serve-notices.md`), done; then, if wanted, several accounts.

## 11. Open questions

- **Size.** The binary is 27 MB today. Pages and the server should add less than 2 MB, since PostgreSQL and DBOS are in it already; SAML may add more. Measured in step 2: pages, server and worker add 1.1 MB.

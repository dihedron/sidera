# An API for programs in `sidera serve`

Status: **done**, in 0.22.0 (approved on 2026-12-29, with the four points of section 10). Backlog B-62. Step 5 of [sidera-serve.md](sidera-serve.md), whose sections 4.4 and 4.5 it completes.

## 1. Purpose

A program starts voyages and follows their runs: a pipeline that deploys after a build, a portal, a monitoring system that starts a repair. Today only a person with a browser can. The command line and the library `pkg/engine` run courses, but beside the server: without its voyages, its roles and its audit log.

Not here: managing users, roles and projects from a program; approving commits; a client in the command line; webhooks that the server calls (section 9).

## 2. Decisions

| Decision | Choice | Why |
| --- | --- | --- |
| Style | REST with JSON over HTTPS, under `/api/v1` | Every language, `curl` and every CI system can use it. The model is small: voyages, runs, events |
| gRPC | No | A second interface to secure, document and keep in step, for the same few calls. The model does not stand in its way later |
| Who a program is | A **program**: a user of a kind of its own, made by an administrator, without a password, that can never sign in to the pages | Roles, groups, the audit log and disabling work as they are. A program does not stop when the person who set it up leaves |
| Tokens of people | Not now | A person's rights depend on their provider, which is asked again with the state of a browser session. A token has none, so it would outlive the person's leaving |
| What a program may do | What its roles say, but never administer or approve | Approval is there so that a person reads what changed |
| Description | OpenAPI 3.1, a file in the binary, at `/api/v1/openapi.yaml` | Clients can be generated. A test holds it against the routes and the answers |
| A page to try it | `/api-ui/`, for people who have signed in, made from the description by [openapi-ui](https://github.com/dihedron/openapi-ui) with `go generate` | A person pastes the token of a program; their session does not count, because `/api/` reads no cookies. A test holds the page against the description |

## 3. Tokens

- A program has at most five tokens at a time, so that one can be replaced without an interruption. An administrator makes them on the page of the program, which shows a token once.
- A token is `sidera_` and 32 random bytes in base32. The prefix lets scanners of secrets find one that leaked. The database has its SHA-256 only: with 256 random bits, a slow hash adds nothing.
- Each has a name, an end, 90 days from now unless chosen, one year at most, and when it was last used, to the hour. The page marks those that end within 14 days.
- It can be tied to networks (`192.0.2.0/24`); a request from elsewhere is refused.
- Taking a token away, or disabling its program, counts from the next request, and ends streams of events within a minute. A run that has started goes on, as with people.

A request carries it in `Authorization: Bearer`, and nowhere else: not in the URL, which logs keep. `/api/` does not read cookies, so that no other site can use the session of a person; the pages do not read tokens.

## 4. What there is

| Request | What it does | Role |
| --- | --- | --- |
| `GET /api/v1/voyages`, `/voyages/{id}` | The voyages that the program may see | viewer |
| `GET /api/v1/voyages/{id}/course` | The parameters of its course: types, defaults, texts | operator |
| `POST /api/v1/voyages/{id}/runs` | Asks for a run | operator |
| `GET /api/v1/runs`, `/runs/{id}` | Runs, the newest first; `?voyage=`, `?state=` | viewer |
| `GET /api/v1/runs/{id}/events` | Its events | viewer |
| `POST /api/v1/runs/{id}/apply` | Applies what a simulation showed, if the commits are the same | operator |
| `POST /api/v1/runs/{id}/cancel`, `/resume` | As the buttons do | operator |
| `GET /api/v1/fleets`, `/fleets/{id}` | Fleets and their hosts, without secrets | viewer |
| `PUT`, `DELETE /api/v1/fleets/{id}/hosts/{name}` | A host of a fleet that lives in the server | fleet manager |
| `GET /api/v1/me` | The program, its roles, and the end of its token: a check of the setup | none |

```bash
curl -fsS https://sidera.example.org/api/v1/voyages/12/runs \
  -H "Authorization: Bearer $SIDERA_TOKEN" -H "Idempotency-Key: build-4711" \
  --json '{"mode": "apply", "params": {"version": "1.4.2"}}'
```

```json
{"id": 871, "voyage": {"id": 12, "name": "deploy shop"}, "mode": "apply", "state": "queued", "url": "https://sidera.example.org/runs/871"}
```

- **Values** of parameters have their JSON type. They are checked against the course by the worker, as those of the pages are; a secret is a reference, never its value.
- **Following a run:** `GET /runs/{id}?wait=60` answers when the run has ended, or after 60 seconds at most: a loop of three lines in a shell. Events come as a page of JSON, `?after=` the last one, or, with `Accept: text/event-stream`, live as the browser gets them; `Last-Event-ID` goes on where a stream broke off.
- **Repeating a request:** a client that got no answer cannot know whether the run was asked for. With the same `Idempotency-Key` within 24 hours, it gets the same run again and not a second one; the same key with another request is an error. The key is optional, and the manual always uses it.
- **The result** of a run, which `main` returns, has no field of its own. It is `main` in the attributes of the last event, `run.end`, with its secrets masked. (This said until 2026-12-29 that it is sealed for the worker. What is sealed is what the engine records of each operation, to resume a run.)
- **Errors** are `application/problem+json` (RFC 9457), with a `code` that does not change, such as `not_allowed`, `voyage_sets_parameter` or `commit_changed`. What the program may not see is `404`, as in the pages.
- **Lists** have `limit`, 50 unless set and 200 at most, and `next`.
- **Limits:** 20 requests in a second, 10 streams and 50 queued runs for each program; beyond that `429` with `Retry-After`. Bodies up to 1 MiB, and fields that nobody knows are an error.

Until 1.0.0 the API may change between releases, as everything else; the changelog says how.

## 5. How it is built

The handlers call the functions of `internal/serve/store` that the pages call, with the program as the actor: rights are checked in one place. `internal/serve/api` holds the handlers, the types of the answers and the OpenAPI file; no library is added.

Tables: `programs` are rows of `users` with the provider `program`, a name that no provider in `serve.yaml` may take; `tokens` (account, id, user, name, hash, networks, made, ends, last used); `requests` (account, user, key, hash of the request, run, time), emptied after a day.

The audit log names the program and the token: `ci-shop/build-server`. Making and taking away a token is in it, and so are refused tokens, without the token, at most once a minute for each address.

## 6. Threat model

| Threat | Mitigation | What remains |
| --- | --- | --- |
| A token leaks | Its end, networks, only the roles it needs; the prefix for scanners; the time of its last use on the page | Whoever has it can do what the program may, until somebody takes it away |
| A token reaches a log | Header only; the redactor knows its form; the server never logs it | The logs of the client and of a proxy in between |
| The database leaks | Hashes of 256 random bits | |
| Tokens are guessed | 256 bits; no answer tells a wrong token from an old one | |
| A page of another site uses a person's session | `/api/` reads no cookie, and sends no CORS header | |
| A program raises its own rights | No request for roles, programs, tokens, projects or approvals | A fleet manager can add a host, and voyages then run on it: as for people |
| A program starts too much | Limits for each program; leases on the hosts | |
| The answer is lost, and the client asks again | `Idempotency-Key` | A client that does not send it |
| Text of a host attacks the client | JSON with its content type and `nosniff`; control characters escaped | A client that prints it to a terminal unescaped |

## 7. Tests

- Every request with every role, with none, with a token that has ended, was taken away, comes from another network, or whose program is disabled: from one table, as for the pages.
- The same request twice at once, with one key: one run.
- Every answer against the OpenAPI file, and every route in it.
- A cookie on `/api/`, and a token on the pages: refused.
- Fuzz targets: the header, the bodies, the key.
- In the soak: programs that start and follow runs over the API while web processes are stopped, with no run lost and none twice.

## 8. Steps

| Step | Content |
| --- | --- |
| 1 | Programs and tokens: tables, pages, the audit log; `GET /me` |
| 2 | Voyages and runs: ask, wait, cancel, resume, apply; idempotency; limits; OpenAPI |
| 3 | Events as pages and as a stream; fleets |
| 4 | The manual, with a pipeline for GitHub Actions and one for GitLab CI; the soak |

Steps 1 and 2 are a release that can be used.

## 9. Later

- Sign-in of workloads without a lasting token: the OpenID Connect tokens that GitHub Actions and GitLab CI give to their jobs, and SPIFFE (B-3). The table of tokens becomes one way among others. This is the better end state for pipelines, as nothing is left to leak.
- Webhooks when a run ends.
- `sidera voyage run` on the command line, as a client of the server.

## 10. Decided with the approval

1. REST only, no gRPC.
2. Programs with their own roles, and no tokens for people for now.
3. Programs never approve commits nor administer.
4. A token ends after one year at most.

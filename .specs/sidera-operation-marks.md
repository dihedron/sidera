# Three marks for operations

Status: approved, 2026-12-27 (backlog B-52; the implementation was requested the same day). For sidera 0.17.0.

## 1. Why

The manifest marked an operation `idempotent` or not. `cmd.query`, which only looks, and `file.content`, which writes, had the same mark, so sidera could not say whether a module changes anything, nor where. Whoever is about to run somebody else's course wants to know that first.

## 2. The marks

| Mark | Meaning | A second run | In a simulation | After a crash (§12 of the core spec) |
| --- | --- | --- | --- | --- |
| **reads** | It looks, and changes nothing | reads again, never a change | runs | repeated |
| **ensures** | It brings something to a state, and leaves it alone if it is there | no change | `Check` runs, and predicts | repeated |
| **acts** | It does its work each time | does it again | is not called: a change is predicted | not repeated without `--rerun-inflight` |

An operation without a mark **acts**: the careful reading.

Two facts go with the mark:

- **claimed**: the operation runs a script that the course gives it, and the mark is what the author of the course says of that script. `cmd.query` and `cmd.ensure` are such, and `lxd.exec_query`. sidera does not check it, and every report says so.
- **changes_controller**: the operation runs on a host, and what it changes is on the controller. `file.fetch` is the only one.

## 3. The protocol and the SDK

In `plugin.proto`, the field 6 of `Operation`, `bool idempotent`, becomes `Effect effect`, with `EFFECT_ACTS = 0`, `EFFECT_ENSURES = 1` and `EFFECT_READS = 2`. A bool and an enum are the same on the wire, so the released plugins, which send `true` or nothing, are read as **ensures** and **acts** without any code for it, and a new plugin works with an older sidera, for which 2 is `true`. The version of the protocol stays. New fields: `bool claimed = 12` and `bool changes_controller = 13`.

In the SDK, `Effect` (`sdk.Acts`, `sdk.Ensures`, `sdk.Reads`) replaces `Idempotent`; `Claimed` and `ChangesController` are fields of the types that can have them. An operation that reads has a `Check` and nothing else. This breaks the source of plugins, not the released binaries; the project is before 1.0, so no alias is kept.

The registry refuses a manifest with an unknown effect, a `fused_check` that does not ensure, a `claimed` that acts, and a `changes_controller` that reads or is not on a host.

At run time an operation that reads is called with `Check` only, never `Apply`. If it answers that a change is due, the call fails with `plugin_contract`: the mark is wrong.

## 4. What is reported

sidera lists operations with their marks and the place of the effect: **hosts** (`target`), **API** (`api`) or **controller** (`local`, and `changes_controller`). `http.request` acts from the controller, and is listed there.

For a course, it lists what the entry function may reach: what it names, what the functions and values that it names name, and so on through the modules. A course that shows the state of a cluster only reads, though its module can also restart a member. For a module alone, it lists all that the source names.

- `sidera course show` prints a line for each module that has operations in reach, and `-o json` has `operations`, a list of `{name, effect, on, claimed}`.
- `sidera course preflight` prints one line, `effects:`, for the course. It starts with `only reads` when that is so.
- `sidera module show` prints the module's own. It starts the project's plugins for their manifests; an operation of a plugin that is not pinned, or does not start, is listed as `unknown`.
- `sidera operation list` and `operation show` print the mark in place of `idempotent`.
- `sidera serve` shows the course's line above the buttons Simulate and Apply.

The list is read from the source, without running it, and errs on the side of too much:

- an operation counts when it is named, called or not: `retry(lambda: ...)`, a function in a dictionary, a branch never taken;
- a namespace that is used as a value (`ns = cmd`, `f(cmd)`, `getattr(cmd, n)`) counts for all its operations, in the module that loads it. So a namespace that another module gets from it is not lost;
- a statement at the top level of a module counts in every course that loads it, if it may put a function where its name does not show (`OPS.append(run)`).

It says what a course may do, not what a run will do. The `@std` modules load no operation, which a test keeps so.

## 5. Threat model

| Threat | Answer |
| --- | --- |
| A course looks harmless in the report, and is not | Section 4: names, not calls, and whole namespaces when they escape. There is no other way to an effect than an operation from `@op//`. The tests cover tables, default values, lists that grow at load, aliases, `getattr`, lambdas and re-exports |
| A script under `cmd.query` changes the host | It cannot be prevented: it is the author's word. `claimed` marks it wherever the report shows it, also next to `only reads` |
| A plugin lies about its mark | A plugin is trusted code (§9). An operation that says it reads and reports a change fails |
| An old plugin, without the new marks | Its operations that read are listed as **ensures**: too much, never too little |
| A manifest with strange names | As today: the names are identifiers, and texts are printed without control characters |

## 6. Not included

A policy that refuses courses by their marks, and marks on the functions of a module: a function has no mark of its own, and may do what its module does.

## 7. Acceptance

1. The marks of every std operation are what section 2 says, in a test that lists the ones that read.
2. An operation that reads is never applied, runs in a simulation, and fails with `plugin_contract` when it reports a change.
3. A manifest with `idempotent = true`, as the released plugins send it, is read as **ensures**.
4. The reports of section 4, with each way of escaping in it.
5. `make lab` passes: the operations that read work on real hosts.

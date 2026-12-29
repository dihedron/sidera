# sidera as a library

- **Status:** Approved, 2026-12-27
- **Backlog:** B-44
- **Needed by:** `sidera-serve.md`, its first large user

## 1. Goal

A Go program can load a project, see what a course asks for, simulate it, apply it, follow it and resume it, without starting the `sidera` command. The command line becomes the first user of the package, so there is one way to run a course.

## 2. What stays out

- The insides: the language, the scheduler, SSH and the plugins stay under `internal/`. The package is what a program needs to run courses, and no more.
- Operations written in the caller's own Go code. A plugin does that.
- A promise of compatibility before 1.0.0.

## 3. Today

The steps of a run are in `internal/command/course`. They take the signals of the process, write to its standard output, read `SSH_AUTH_SOCK`, and keep the logbook in files. Two package variables, `Stdout` and `Stderr`, are shared by all runs of a process.

## 4. Design

The package is `pkg/engine`:

```go
p, err := engine.Open(dir, engine.Options{State: url}) // PostgreSQL; none for runs that cannot be resumed

c, err := p.Course(ctx, file, "main") // without running it
c.Params                              // name, type, values, default, text
c.Modules                             // the versions, plugins and tools each asks for

r, err := p.Run(ctx, engine.Run{
	File:   file,
	Mode:   engine.Apply, // or Simulate
	Params: map[string]string{"release": "1.4"},
	Fleet:  []string{"fleet.json"}, // files or plugins; empty for the project's own
	Limit:  "group:web",
	Events: func(ctx context.Context, e engine.Event) error { … },
})
r.Value; r.Changed // the value of main, how many operations changed something

r, err = p.Resume(ctx, engine.Resume{RunID: id, RerunInFlight: true})
```

- **A run is one call**, which returns when the run ends. A caller that does something else meanwhile puts it in a goroutine: a handle with a `Wait` would add nothing.
- **No state of the process:** no signals and no standard output. Relative paths are those of the process, and so is the environment that `env:NAME` references read, as a secret's reference has no other place to come from. Several runs can go on at once in a process.
- **To cancel is to end the context.** A durable run can then be resumed. A run cancelled while it is prepared is `aborted`, not `usage`.
- **Events** are those of the logbook, already redacted, in order, with exported names for their types. The function is called in one goroutine for each run: one for each event would lose the order. Up to 1024 events wait for it, then the run does, since dropping them would hide what happened. The run returns after the last call. The logbook is written in step with the run, not through this queue. After an error of the function it gets no more of them; the run goes on, as with a full disk, and returns the error at its end.
- **A call for an event has a time limit**, `EventTimeout`: 30 seconds unless the program says otherwise, none if it is negative. (Approved 2026-12-27.) Without one, a function that never returns holds the run for ever, at its end or when the queue is full. When the time is over the context of the call ends, and the run treats it as an error of the function. As Go cannot stop a function, one that ignores its context is left behind, and is not called again: two calls at once would lose the order. The limit is in seconds, as the queue takes up short delays and a commit in a database can take a while. The context does not end when the run is cancelled, since the last events are still to come. The command line and `sidera serve` set no limit: a terminal may be paused, and a lost event is worse than a run that waits.
- **The version** of the engine, which `REQUIRES`, the plugins and `resume` compare, is that of the module in a program that is not `sidera`. A local copy (`replace`) has none, as with `go build`.
- **The logbook** is an interface, `Logbook`: write an event, store a snapshot, close. The files of `.sidera/runs` are used when a program gives none.
- **A fleet as data** is a source whose name ends in `.json`: hosts and groups with the arguments of `host()` and `group()`. It is read strictly (unknown and repeated names are errors, sizes as for a fleet file) and never evaluated. A password that is not a reference is refused, and the error does not repeat it. Among variables, `{"$secret": "REFERENCE"}` is a secret. A resumed run finds the file where it was, as with the other kinds.
- **Errors** carry a kind (`usage`, `incompatible`, `away`, `failed`, `aborted`, `interrupted`), which the command line turns into its exit statuses.

`sidera serve` reads projects and courses with the package, and still gives each run a process of its own (`sidera-serve.md` §4.2): a package cannot keep a run that uses up the memory from ending the server.

## 5. Threat model

| Threat | Mitigation | What remains |
| --- | --- | --- |
| A course runs code in the caller's process and with its rights (`local.*`) | The documentation says so first; plugins are processes of their own | A program that must not trust its courses starts them in a child process with fewer rights |
| Secrets of one run reach the events of another | Each run has its own redactor and secrets | |
| A caller logs what it should not | Events and errors are redacted before the caller sees them. So are results: a program cannot take a secret out of a run through them | |

## 6. Tests

- The tests of the command line pass unchanged on the package.
- Two runs at once in a process, with different parameters, secrets and logbooks, under the race detector.
- A fuzz target for the fleet as data.
- An example program in `docs/example/engine`, built and run by the tests.

## 7. Steps

1. The package, with the command line on it: no change that a user can see. Done.
2. The logbook as an interface; the fleet as data; what a course asks for, and `sidera course show`; the example; a chapter of the manual. Done.

## 8. License

With sidera under AGPL-3.0, a program that links this package has to be released under the same license when it is distributed or offered over a network. That is intended. The holder of the copyright can grant other terms.

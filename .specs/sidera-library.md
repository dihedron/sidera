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
p, err := engine.Open(ctx, dir, engine.Options{Logger: log})
defer p.Close()

c, err := p.Course("main.star", "main")
c.Params()    // name, type, default, limits, text
c.Requires()  // versions, plugins, tools

run, err := c.Start(ctx, engine.Run{
	Mode:   engine.Apply, // or Simulate
	Params: map[string]string{"release": "1.4"},
	Fleet:  fleet,        // data, a file or a plugin; nil for the project's own
	Limit:  "group:web",
	Events: func(e engine.Event) error { … },
	State:  state,        // PostgreSQL; nil for a run that cannot be resumed
})
result, err := run.Wait() // the value of main, what changed, the exit status

run, err = p.Resume(ctx, runID, engine.Resume{RerunInFlight: true})
```

- **No state of the process:** no signals, standard output, working directory or environment, unless the caller passes them. Several runs can go on at once in a process.
- **To cancel is to end the context.** A durable run can then be resumed.
- **Events** are those of the logbook, already redacted, in order. An error from the function stops the run, as a full disk does today.
- **The logbook** is an interface with two functions, to write an event and to store a snapshot. The files of `.sidera/runs` are one implementation, and `sidera serve` adds the database.
- **Errors** carry a kind (`usage`, `incompatible`, `failed`, `aborted`), which the command line turns into its exit statuses.

`sidera serve` reads projects and courses with the package, and still gives each run a process of its own (`sidera-serve.md` §4.2): a package cannot keep a run that uses up the memory from ending the server.

## 5. Threat model

| Threat | Mitigation | What remains |
| --- | --- | --- |
| A course runs code in the caller's process and with its rights (`local.*`) | The documentation says so first; plugins are processes of their own | A program that must not trust its courses starts them in a child process with fewer rights |
| Secrets of one run reach the events of another | Each run has its own redactor and secrets | |
| A caller logs what it should not | Events and errors are redacted before the caller sees them. Results are values: secret ones keep their type and print masked | |

## 6. Tests

- The tests of the command line pass unchanged on the package.
- Two runs at once in a process, with different parameters, secrets and logbooks, under the race detector.
- An example program in `docs/example/engine`, built and run by the tests.

## 7. Steps

1. The package, with the command line on it: no change that a user can see.
2. The logbook as an interface; the example; a part of the manual.

## 8. License

With sidera under AGPL-3.0, a program that links this package has to be released under the same license when it is distributed or offered over a network. That is intended. The holder of the copyright can grant other terms.

# AGENTS.md - Project Guidelines

## Build, Test, and Lint Commands
* **Run Tests:** `go test -v ./...` (with coverage, as CI: `make test`)
* **Run Specific Test:** `go test -v ./internal/command/version -run TestCheck`
* **Lab:** `make lab` runs the engine against real `sshd` targets in containers (Debian, Ubuntu, AlmaLinux 9 and 10, Alpine); run it after any change in `internal/remote`. `make lab-vms` does so on virtual machines of six distributions, two of them in two releases, restarts included (`test/lab`, needs LXD), and `make lab-bsd` on FreeBSD, OpenBSD and NetBSD (`test/lab/bsd`). `test/lab/serve/serve.sh` builds the lab of `sidera serve` (replicated PostgreSQL, load balancer, several workers) and soaks it with faults; `test/lab/signin/keycloak.sh test` signs in to it at a real Keycloak in a container (after any change in `internal/serve/signin`)
* **Lint:** `make lint` (gofmt, go vet, golangci-lint with gosec); every build runs it first
* **Build Binary:** `make` (goreleaser, single target, into `dist/`)
* **Release:** `make release-[major|minor|patch]` depending on whether we are increasing the major, minor or revision level in semantic versioning (e.g. v1.2.3); the tag push runs the Release workflow
* **Before committing:** `make secrets` (gitleaks and TruffleHog, history and working tree) and `make vuln` (govulncheck)
* **Other arguments:** run `make help` to get a list of available command line switches.

## Spec-Driven Development (SDD) Workflow
1. **Never code blind:** All new features or non-trivial bug fixes must have an approved specification file in the `.specs/` directory before writing implementation code.
2. **Plan first:** Always use Claude's `/plan` mode to review requirements against the codebase before editing files.
3. **Threat Model:** Whenever developing a complex solution, check that there is a Threat Model in the spec, ask for one otherwise, and take it into account when designing the solution itself and writing the code.
4. **Test-Driven Implementation:** Write unit or integration tests matching the acceptance criteria in the spec *before* writing the implementation code.
5. **Compliance Audit:** Before finishing a task, verify that the implementation matches the API contracts, data models, and edge cases defined in the active spec.
6. **No Secrets in Commits:** Before committing anything, check with all available local tools (e.g. gitleaks, trufflehog; `make secrets`) that no secrets are in the sources being committed. 
7. **No vulnerable dependencies in Commits:** Before committing, run govulncheck (`make vuln`) and check that there are no vulnerable dependencies in `go.mod`.
8. **No unneeded backward compatibility:** Backward compatibility is not necessary (and should be avoided if it complicates code, introduces warts or hinders comprehension of the design and the code) until a product's major version (e.g. v1.0.0) is released, and even then it may be worth evaluating costs and benefits of keeping the product backward-compatible versus bumping the product's major version. Always ask for the user's choice unless the decision is trivial.
9. **Fuzzy Testing and Benchmarking:** Propose fuzzy testing and benchmarking when reasonable; parsers of untrusted input (scriptlet result records, plugin manifests, fleet files, version strings) always get a fuzz target. `make fuzz` runs them all.
10. **Lab Testing:** Whenever applicable, propose to set up a lab environment to cover complex integration scenarios; don't shy away from proposing more coverage scenarios, including lengthy stress tests and chaos monkey to check for correctness under random conditions (e.g. race conditions, malfunctions), whenever reasonable. For sidera this means real targets of several families (Debian/Ubuntu, RHEL-like, Alpine/BusyBox, a BSD) on LXD or OpenStack, so that every `srlib` shim and feature test runs against the shells and tools it claims to support.
11. **Up-to-date Documentation:** Always keep documentation up to date and aligned with the code and the product behaviour.
12. **Publish Documentation:** Always produce and attach to the release the product's Manual, one per component (`.specs/sidera-docs.md`), with parts for setup, operation and architecture and design (for sidera also language and plugin development), in PDF from AsciiDoc (or Markdown) sources, set by aldvs in the `sidera` theme; landscape pages where tables or diagrams do not fit.
13. **Sane Commits:** before every commit, run `go test ./...` (and `make lint`), unless the commit changes no code and no test input (documentation only). Check that everything is still sane.
14. **Overnight Runs:** Any run that takes hours (soak and chaos runs, full lab rebuilds, release-run campaigns) is written up as a plan and run in an overnight, unattended session, never started in the middle of a working day: propose it, say how long it takes, and report the outcome in the morning.
15. **Hourly Checks:** Any soak, campaign or other lengthy test (more than about an hour) is checked every hour while it runs (a scheduled check, not an occasional glance): is it still running, are failures or errors growing, is the lab healthy (hosts reachable, disk). On a real product failure, evaluate whether to stop, fix and restart on the fixed code; failures of the lab or tooling are fixed in the lab. Report each check in a line.
16. **Coverage:** The target is 80% statement coverage. Reach it progressively: every piece of code a change touches or adds ends at 80% or more (Codecov enforces it on the patch); the rest is backlog, and the project figure only rises.
17. **Commit and PR names:** New commits and PR/MR titles use Conventional Commits.
18. **README on release:** Before tagging a release (`make release-*`), update README.md in the tagged tree: the version and the known limits, with their backlog numbers, in its Status section, and a section for the version on top of its Changelog, at the end of the page (with "Before upgrading" when the language, the plugin protocol or the configuration changed). The examples stay at the top, right after what sidera is.
19. **Up-to-date dependencies:** Keep dependencies at their newest versions, and `main` at or ahead of Dependabot's PRs (merge or close them). A two-week cooldown after an upstream release is fine, but a release that fixes a security issue goes in at once. Update with `go get -u ./...` and `go mod tidy`, run govulncheck, read the release notes for security fixes, and regenerate the protobuf code of the plugin protocol with generators matching the runtime versions.
20. **Documentation that the editor shows:** everything that a course can see is documented in the format that sidera's language server (`sidera lsp`) and the VS Code extension (`sidera-vscode`) read (`.specs/sidera-language-server.md` §2): the builtins and the types of the language (in the embedded documentation), the std operations (`Doc`, and a `doc` for every argument and result), the modules of `@std`, and every other `.star` file outside `testdata/`: a docstring for the module and each function, with `Args`, `Returns`, `Fails` and `Example`, a comment above each public constant, and a `doc` for every setting of `PARAMS`. Nothing new is merged without it, and a change of behaviour changes it in the same commit. The tests of `internal/lang` check the builtins, the std operations and `@std`; check a course or a module with `sidera module show --strict FILE`, and what the editor shows with `sidera operation show` and `sidera module show`.

## Coding Style & Architecture Standards
* **Language/Framework:** Go (Golang), standard library first; propose additional libraries where applicable. No cgo: the release binaries are static.
* **Error Handling:** Never swallow errors. Wrap errors using `fmt.Errorf("context: %w", err)` and never panic on data the caller supplies (a program, a fleet, a plugin's answer, a scriptlet's output): return an error. Errors that reach the user name the host, the operation and the call site. Log errors where they occur using `log/slog`; a library takes its logger from the caller and keeps no global.
* **Comments:** Every function that is not trivial has a doc comment, private ones too: what it is for, what its arguments and results mean where the names do not say it, what it refuses, and why it is done this way when another way looks simpler. It does not retell the code. A comment is changed together with the code it describes.
* **Concurrency:** Use explicit context propagation (`context.Context`) across all SSH sessions, plugin calls, network requests and background workers; cancellation and deadlines (per operation, per run) travel through it.
* **Logging:** Use structured logging (with `log/slog`) with contextual keys (`run_id`, `task_id`, `host`, `op`, `plugin`). Never log raw secrets, tokens, or PII: values typed `secret` go through the redactor before any log, event or error.
* **Static text:** Static text (the `srlib` shell library and the scriptlets, JSON Schemas, templates, shell completion scripts) lives in its own human-readable file next to its package and is loaded with `//go:embed`; shell code is never built by string concatenation in Go. The same holds for tests: a Starlark course, a script or a configuration longer than three lines is a file in `testdata/`, embedded and read with `testFile`; only the short cases of a table stay in Go.
* **Target-side shell:** Scriptlets are POSIX `sh` (checked with `shellcheck -s sh` and run under dash and BusyBox ash in tests); anything beyond the required tools of spec §10 is feature-tested first and has a fallback or a `missing_tool` error.

## Project Structure Overview
* `cmd/` - Application entrypoints and main binaries (`cmd/sidera`); for details on how the application command lines are structured, see the paragraph on command line arguments.
* `internal/` - Private application and library code; the commands live in `internal/command/<object>` and the root in `internal/command`.
* `pkg/` - Public library code: the engine as a library (`pkg/engine`: load, run and resume courses; the command line runs on it), the build metadata injected at link time (`pkg/metadata`), the versions and their ranges (`pkg/semver`), the plugin protocol (`pkg/plugin/v1`; `make proto` regenerates its Go code) and the plugin SDK (`pkg/sdk`, with its conformance harness in `pkg/sdk/sdktest`).
* `.specs/` - Feature design documents and architectural specifications; start from `sidera-core-engine.md`, and see `sidera-ansible-builtin-assessment.md` for the operations the core ships, `sidera-plan.md` for the v1 milestones and `sidera-backlog.md` for the work agreed for later.
* `test/lab/` - The lab of virtual machines.
* `packaging/` - Post-install script of the Linux packages.
* `*.mk` - The build: `go.mk`, `help.mk` and `release.mk` are identical in raphael, veho and ligo (keep them in sync with those copies); `Makefile` and `custom.mk` hold this project's settings and targets. Run `make help`.

## Project Notes
* **Explicit over implicit:** no global mutable state in the language runtime, no implicit fact gathering, no variable precedence ladder: data moves through arguments, return values and fan-out results (spec §8). A change that adds hidden state needs the spec changed first.
* **Termination and determinism:** programs cannot loop forever (no `while`, no recursion, step budgets, per-operation and run deadlines) and see no clock, randomness or environment except through `ctx` (spec §3). Every new builtin keeps both properties.
* **The engine owns SSH:** plugins never hold credentials or open connections; they run scriptlets through the Executor callback with a per-call host handle (spec §9). Do not add a path around it.
* **Durability is optional:** the scheduler and the operations call the `Durability` interface only, never DBOS directly; the same code runs with no state store or with PostgreSQL (spec §12), and the tests run against both. Every operation is a step: replay returns recorded results.
* **Minimal target footprint:** a target needs `sshd` and a POSIX `sh` only; nothing is installed or left behind on it (spec §10).

## Command line
Each application supports command line switches.
The command line arguments parsing is based on `github.com/jessevdk/go-flags`. Where applicable, the command line follows the simple convention:
```bash
$> my-application <object> <verb>
```
where the <object> is the type of resource to act upon and <verb> is the action. This is similar to how docker works (e.g. docker image list). The one verb that displays an object is `show`. Programs are courses, applied as the object `course` (`sidera course apply|simulate|preflight|test`); the words of the star journey (course, fleet, logbook) are in spec §13, Names; the only exceptions are the process commands `version` and `completion`. The commands of spec §13 follow this convention.
All applications should provide a version switch, with a one-liner compact mode and a verbose mode providing more detailed information at least about the application, its version, license, author, build and packaging environments; `-u` asks GitHub for the latest release and says when it is newer.

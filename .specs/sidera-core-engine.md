# Sidera — Core Engine Specification (Draft)

Oct 24, 2026 · @Andrea Funtò

## 1. Purpose and principles

Sidera is an agentless configuration and orchestration engine: administrators write programs in a deterministic, always-terminating Starlark dialect; the engine runs them on a controller and acts on targets through plugins over SSH (POSIX `sh`) or remote APIs. Everything that Ansible hides in YAML — loops, variable scoping, host fan-out, handlers — is an ordinary, visible construct in the program.

### Goals

- **Explicit data flow.** Every value an operation uses arrives as an argument; every value it produces is a return value. No global fact cache, no variable precedence ladder, no implicit `register`.
- **Explicit concurrency.** Fan-out across hosts, batching, ordering and joins are language primitives with visible failure policies.
- **Minimal target footprint.** A target needs `sshd` and a POSIX `sh`. Anything richer (`bash`, `python3`, `systemctl`, `curl`) is detected and used opportunistically, never required.
- **Guaranteed termination.** A program cannot loop forever; operations have deadlines; a run has a global budget.
- **Typed boundaries.** Operations declare input and output schemas; mismatches fail at call time with a precise message, before anything touches a target.
- **Extensibility through plugins.** The core ships with no domain knowledge beyond a small standard library; packages, files, services, OpenStack, etc. are plugins (HashiCorp `go-plugin`, gRPC).
- **Machine-readable output first.** Every run produces a structured event stream; human rendering is a view on it.

### Non-goals (v1)

- A target-side agent or daemon.
- A pull mode or a long-running convergence server.
- Windows targets (the transport abstraction leaves room for WinRM later).
- Full Turing completeness: unbounded loops and recursion are deliberately excluded.
- Compatibility with Ansible playbooks or roles.

### Design principles

1. **Programs are plans, operations are effects.** Starlark code computes *what* to do; only operations touch the world, and only through the engine.
2. **One host, one value.** A `Host` is a value you pass around, not an ambient context. An operation always names the host it acts on.
3. **Values crossing a concurrency boundary are frozen.** This is Starlark's native immutability model, reused as the safety rule for parallelism.
4. **Fail loudly, recover deliberately.** Errors abort by default; recovery is an explicit `attempt()` with a typed outcome.
5. **Same program, two modes.** Every operation supports `check` (predict, no change) and `apply`; the program does not branch on mode.

## 2. Architecture

A single Go binary (`sidera`) is the controller. It evaluates the program, owns every SSH connection, launches plugins as child processes, and emits events. Plugins never open SSH connections themselves: they ask the engine to execute scriptlets on their behalf through a callback channel. This keeps credentials, connection pooling, privilege escalation and logging in one place.

| Component | Responsibility |
| --- | --- |
| Loader | Resolves `load()` paths, verifies module hashes against the lockfile, caches compiled modules |
| Starlark runtime | Executes the program; one Starlark thread per logical task; enforces step budgets |
| Scheduler | Implements `parallel`, `serial`, `spawn`/`join`; owns per-host concurrency limits and failure policies |
| Operation registry | Maps `namespace.name` to a plugin operation and its schemas; validates arguments and results |
| Plugin host | Starts, handshakes, health-checks and stops plugins (`go-plugin`, gRPC); hosts the Executor callback service |
| Transport | SSH client pool (one multiplexed connection per host), file transfer, privilege escalation, the `srlib` shim bootstrap |
| Fleet | Builds the immutable host graph from static files and fleet plugins |
| Event bus | Ordered, structured events; feeds renderers, the run record and external sinks |
| Secret store | Resolves secret references lazily; tracks secret values for redaction |

**The engine owns SSH; plugins reach hosts only through it.**

```mermaid
flowchart LR
  subgraph C["sidera controller (one Go binary)"]
    INV["Fleet<br/>frozen hosts, groups, vars"] --> RT["Starlark runtime<br/>program, load(), step budget"]
    RT --> SCH["Scheduler<br/>parallel, serial, spawn, join"]
    SCH --> REG["Operation registry<br/>typed schema checks"]
    REG --> PH["Plugin host<br/>go-plugin over gRPC"]
    EB["Event bus<br/>ordered structured events"]
    TR["SSH transport<br/>SSH pool, become, srlib"]
  end
  PH -- gRPC --> PL["Plugins<br/>one process each"]
  PL -- api ops --> CLOUD["Cloud APIs<br/>OpenStack and others"]
  PL -- Executor callback --> TR
  TR -- "SSH, sh -s" --> TGT["Targets<br/>sshd + POSIX sh only"]
  EB --> SINKS["Sinks<br/>terminal, JSONL, record, OTel"]
```

Operation calls flow down from the program to the plugins; target-side work comes back through the Executor callback, so every command on a host passes through the engine's transport.

### Run lifecycle

1. **Resolve.** Parse the CLI, load the config and lockfile, start the plugins named in the lockfile, collect their manifests into the operation registry.
2. **Build fleet.** Evaluate fleet sources into a frozen `Fleet` value.
3. **Load program.** Compile the entry module and its `load()` graph; freeze module globals.
4. **Execute.** Call `main(ctx)`; the scheduler runs operations as the program reaches them.
5. **Finish.** Emit the summary, write the run record, stop plugins, close connections. Exit code reflects the outcome (section 11).

The engine is *eager and imperative*: there is no separate planning pass that builds a DAG ahead of time. A plan-style preview is obtained by running in `check` mode, in which operations report predicted changes without making them.

## 3. The scripting language

Sidera programs are standard Starlark (via `go.starlark.net`) with a Sidera-provided set of builtins. There is **no grammar fork**: no new keywords, no new block syntax. Concurrency and control constructs are higher-order builtins that take nested `def` functions. This keeps every existing Starlark tool — formatter (`buildifier`), linters, LSP servers, syntax highlighters — usable as is.

### Why no new keywords

- `go.starlark.net` has no extension hooks in its parser; a fork would have to be maintained forever.
- Nested `def` plus closures already give block-like syntax: a `parallel(hosts, body)` call reads like a block and makes the per-host scope explicit.
- Starlark has no `with` statement, so a scope-style keyword would be the one construct users could not look up in the Starlark spec.

### Termination guarantees

Termination is structural, then enforced by budget:

| Mechanism | What it prevents |
| --- | --- |
| `while` disabled (`resolve.AllowWhile = false`, the default) | Unbounded loops |
| Recursion disabled (`resolve.AllowRecursion = false`, the default) | Unbounded call depth |
| `for` only over finite values (lists, dicts, tuples, `range`) | Infinite iteration |
| `thread.SetMaxExecutionSteps` per Starlark thread (default 10 million) | Pathological but finite computation, e.g. `range(10**12)` |
| Per-operation deadline (default 10 min, overridable per call) | Hung remote commands |
| Run deadline (`--timeout`, default 4 h) | A run that never finishes |

Anything that looks like it needs an unbounded loop ("wait until the VM answers SSH") is a bounded builtin: `retry(fn, attempts=, delay=, backoff=)` and `wait_for(host, condition=, timeout=)`, whose conditions are `ssh` (the host answers and runs a scriptlet), `login` (a new connection can log in, beside the open one, as after a change of the firewall), `port` (`port=` accepts connections on the host itself), `path` (`path=` exists) and `regex` (`regex=` matches the content of `path=`). The bound is always visible at the call site, and no flag re-enables while loops: termination stays structural.

### Determinism

The program has no access to wall-clock time, randomness, environment variables or the local filesystem except through `ctx` (section 4) and declared operations. Given the same fleet, parameters and operation results, a program takes the same path. This makes `check` runs meaningful and run records replayable.

### Modules

Modules use Starlark's native `load()`. Three path forms exist:

| Form | Resolves to |
| --- | --- |
| `load("//lib/web.star", "deploy_web")` | A file relative to the project root (the directory holding `sidera.lock`) |
| `load("@std//net.star", "contains")` | The standard library embedded in the binary |
| `load("@op//pkg", "pkg")` | The operation namespace `pkg` exported by a plugin |

Shared modules come from Git: `load("@git//github.com/org/repo:lib/web.star@v1.2.0", "deploy_web")`. The ref after `@` is resolved once, by `sidera module lock`, and the lockfile pins the module to the commit hash it resolved to; a run never fetches anything the lockfile does not pin. `sidera module vendor` copies the pinned modules into the project for offline or air-gapped runs.

A module declares, with `TOOLS = tools(required = [...], optional = [...], provides = provides(packages = [...], tools = [...]))`, what it runs on hosts beyond `sh`, its builtins and the required utilities of section 10, and the packages it installs; `course preflight` reads its scripts to check it, the run checks what is computed, and hosts are probed for `required` only (`sidera-module-tools.md`).

A module declares the versions it works with, of sidera, of the plugins and of the repositories it loads, with `REQUIRES = requires(sidera = ..., plugins = {...}, modules = {...})`; a plugin declares its range of sidera in its manifest. The engine checks all of it before anything runs (`sidera-versions.md`).

Operations are **not** predeclared globals: a module that installs packages must `load("@op//pkg", "pkg")`. Every module's dependencies are therefore visible in its first lines, and the loader can tell which plugins a program needs before running it. Module globals are frozen after the module executes, so a module cannot hold mutable shared state. Top-level `if` and `for` are allowed (a fleet can loop over a range of hosts); `while` is not, anywhere. Without a `sidera.lock`, the project root is the entry module’s directory, and nothing outside the root can be loaded, through symbolic links either.

### Entry point and parameters

The entry module declares its parameters and a `main` function:

```python
load("@op//pkg", "pkg")

PARAMS = params(
    env = param.string(enum = ["staging", "prod"], default = "staging"),
    nginx_version = param.string(default = "1.26"),
)

def main(ctx):
    web = ctx.fleet.select("group:web and var:env == " + repr(ctx.params.env))
    ...
```

`ctx.params` is a frozen struct validated against `PARAMS` before `main` runs. Unknown `-p key=value` arguments are an error, not silently ignored. On the command line, list and map parameters are written as JSON (`-p tags='["a","b"]'`) and secret parameters as references (`-p token=vault:kv/ci#token`).

### Builtins (summary)

- **Data:** `struct`, `record` (typed struct with schema), `json.encode/decode`, `yaml.decode` and `yaml.encode` (keys sorted, no anchors or tags), `template.render` (text/template with explicit data, no ambient variables), `format.table` (aligned columns).
- **Text:** `re.match/search/find_all/split/sub/escape` on RE2, linear in the text and charged to the step budget by its size (`sidera-course-text.md`).
- **Control:** `parallel`, `serial`, `spawn`, `join`, `attempt`, `retry`, `wait_for` (section 7).
- **Errors:** `fail(msg)` (aborts the current task), `assert_(cond, msg)`. Every error names the file and line it comes from (`lib/web.star:12: ...`).
- **Logging:** `log.info/warn/debug(msg, style = ..., **fields)` — emitted as events, never to stdout directly; `style` (`ok`, `warn`, `error`, `em`) is a name the renderer maps to colours; `print()` is `log.info`.
- **Secrets:** `secret("vault:kv/db#password")` returns an opaque `Secret` (section 4).

## 4. Types and values

Starlark is dynamically typed; Sidera adds a small set of engine types and checks schemas at every operation boundary. Inside a function, values behave like ordinary Starlark values.

### Engine types

| Type | What it is | Key fields / methods |
| --- | --- | --- |
| `Context` | The argument to `main` | `params`, `fleet`, `mode` (`"check"` or `"apply"`), `run_id`, `now` (run start time, fixed for the run) |
| `Fleet` | Frozen set of hosts and groups | `select(expr)`, `group(name)`, `host(name)`, `all()` |
| `Host` | One target | `name`, `address`, `port`, `user`, `vars` (frozen dict), `groups`, `transport` |
| `HostSet` | Ordered, de-duplicated set of hosts | `len()`, iteration, \` |
| `Secret` | Opaque handle to a secret value | `ref` only; cannot be printed, concatenated or compared; passed only to schema fields typed `secret` |
| `Result` | Outcome of one operation on one host | `ok`, `changed`, `skipped`, `out` (typed record), `diff`, `error`, `duration`, `host`, `op` |
| `PerHost` | Map from `Host` to a value, produced by fan-out | `[host]`, `items()`, `values()`, `ok()`, `failed()`, `changed()`, `any_changed`, `all_ok` |
| `Outcome` | Wrapper returned by `attempt()` | `ok`, `value`, `error` (`Error` with `kind`, `message`, `host`, `op`) |
| `Future` | Handle returned by `spawn()` | consumed only by `join()` |
| `Endpoint` | Opaque handle to one connection to one API, made by a plugin’s connect operation (section 6) | plugin and name only; holds secret references, never resolved values; cannot be printed, compared or stored in a record |

### Records and schemas

Operation inputs and outputs are *records*: structs whose fields are declared by the plugin manifest (section 9). Schema field types are `bool`, `int`, `float`, `string`, `bytes`, `list[T]`, `map[string,T]`, `enum{...}`, `record{...}`, `optional[T]`, `secret`, `path` (target-side path, normalised) and `duration` (`"30s"`). Programs can declare their own records with `record("Endpoint", host = "string", port = "int")` to validate data they pass between their own functions.

Typing stops at these boundaries: operation inputs and outputs, `PARAMS`, and values built with `record()`. User functions are neither annotated nor type-checked (Starlark has no syntax for it); a value of the wrong shape fails at the next boundary it crosses, with the field path in the error.

Validation rules:

- Unknown argument names are an error.
- Missing required arguments are an error; defaults come only from the schema, never from fleet or ambient variables.
- Coercion is limited to `int` → `float` and `string` → `duration`/`path`. Everything else must match exactly.
- Outputs returned by a plugin are validated too; a mismatch is a plugin bug and fails the operation with `kind = "plugin_contract"`.

### Freezing and sharing

When a value crosses into a concurrent task (the body passed to `parallel` or `spawn`), the engine freezes it. A task can therefore read anything from its enclosing scope but mutate only values it created itself. Tasks communicate results only by returning them. This removes data races by construction and is the reason there is no `set_fact`.

### Secrets

A `Secret` is resolved by the engine at the moment it is sent to a plugin field typed `secret`, never earlier. The resolved bytes are registered with the redactor, which masks them in every event, log line, diff and error message. Plugins receive secrets in a dedicated gRPC field and must not echo them; scriptlets receive them on stdin or via a file descriptor, never in argv or the environment.

A secret reference names its backend: `env:` and `file:` are built in; `vault:` (Vault and OpenBao, KV and dynamic secrets) and `sops:` (SOPS-encrypted files in the project) are first-party plugins implementing a `SecretSource` gRPC service; any pinned plugin may serve a backend it declares in its manifest, one plugin per backend. Whatever the backend, the engine performs the resolution and registers the value with the redactor; operation plugins only ever receive resolved values in fields typed `secret`. Each reference is resolved once per run and kept in memory for the run; the leases of a run are released at its end, and a plugin's settings take `env:` and `file:` secrets only (`sidera-secret-sources.md`).

`template.render` takes secrets among its data. Then its result is a secret too: the text is rendered only when an operation needs the value, with the secrets resolved, and the result is registered with the redactor before it is used. It goes where a secret goes, such as `secret_data` of `file.content`:

```python
conf = template.render(PATRONI_YML, name = h.name, password = secret("file:.state/passwords/postgres"))
file.content(h, path = "/etc/patroni/veho.yml", secret_data = conf, mode = "0600")
```

Without secrets, `template.render` returns a string, as before. A secret cannot become a string: there is no way back from the result to plain text.

## 5. Fleet

The fleet is an immutable value built before `main` runs and passed in as `ctx.fleet`. Programs select from it explicitly; nothing runs against "all hosts" unless the program says so.

### Sources

A fleet is assembled from one or more sources listed on the command line or in `sidera.yaml`, merged in order:

| Source | Format | Notes |
| --- | --- | --- |
| Static | `fleet.star` | Starlark with only the `host()`, `group()` and `secret()` builtins; no operations, no `load("@op//...")` |
| Static (interop) | `inventory.yaml` / INI | Read-only import of Ansible-style inventories to ease migration |
| Dynamic | Fleet plugin | A plugin implementing the `FleetSource` gRPC service, e.g. OpenStack, Proxmox, LXD, a CMDB; called once per run, result frozen. It may supply host keys (below) |

Example static fleet:

```python
defaults = struct(user = "sidera", become = "sudo")

group("web", vars = {"env": "prod", "http_port": 80})
group("db",  vars = {"env": "prod"})

host("web-01", address = "10.0.1.11", groups = ["web"], **defaults)
host("web-02", address = "10.0.1.12", groups = ["web"], **defaults)
host("db-01",  address = "10.0.2.21", groups = ["db"], vars = {"pg_role": "primary"}, **defaults)
```

### Variables: one explicit merge rule

A host's `vars` are computed once, at fleet build time:

1. Group vars, for each group the host belongs to.
2. Host vars, which may override any group var.

If two groups of the same host define the same key with different values, fleet build **fails** and names both groups, unless the host sets that key itself, which settles it. Every conflict is reported, not only the first. The settings that say how to reach a host merge by the same rule: `jump`, `password`, `become_password` and `ssh_key` are arguments of `host()` and `group()`. There is no precedence ladder, no `group_vars/all`, no command-line override of fleet vars. Values that vary per run belong in `PARAMS`, not in the fleet. `sidera fleet show web-01` prints the resulting vars with the origin of each key.

### Selection

`fleet.select(expr)` returns a `HostSet`. The expression language is small and side-effect free:

| Expression | Meaning |
| --- | --- |
| `group:web` | Members of group `web` |
| `host:web-0*` | Host name glob |
| `var:env == "prod"` | Var comparison (`==`, `!=`, `in [...]`, `exists`) |
| `a and b`, `a or b`, `not a`, `( ... )` | Boolean composition |

Selections are also available as methods (`inv.group("web") - inv.select("var:drain == true")`). The CLI `--limit expr` is intersected with **every** selection the program makes and is reported in the run header, so a limited run is never mistaken for a full one. Selecting an empty set is not an error, but it is reported as a warning event.

### Hosts created at runtime

A provisioning operation returns host data; the program turns it into a `Host` explicitly:

```python
# os is an Endpoint made by openstack.connect (section 6)
vm = openstack.server(os, name = "web-03", flavor = "m1.small", image = "debian-12")
new = host("web-03", address = vm.out.ipv4, user = "debian", groups = ["web"])
wait_for(new, condition = "ssh", timeout = "5m")
```

The new `Host` is an ordinary value. It is not added to `ctx.fleet`; if later code needs a combined set, it builds one (`web = web | hostset([new])`). The run logbook lists runtime-created hosts separately.

A host made at runtime is usually unknown to `known_hosts`. Its key can come with it, read through a channel that does not cross the network the SSH session will use, such as the agent of a virtual machine or the console of a cloud:

```python
lxd.instance(lx, name = "web-03", image = "images:debian/12/cloud", type = "virtual-machine", state = "running", wait_agent = True)
lxd.exec(lx, instance = "web-03", argv = ["cloud-init", "status", "--wait"])   # its user-data installs openssh-server
key = lxd.file_get(lx, instance = "web-03", path = "/etc/ssh/ssh_host_ed25519_key.pub").out.content
ipv4 = lxd.instance(lx, name = "web-03", type = "virtual-machine").out.ipv4    # once cloud-init is done, it has one
new = host("web-03", address = ipv4, user = "debian", host_key = key)
```

`host_key` is a string of one or more public keys in the format of `authorized_keys` and `.pub` files, one per line; comments and empty lines are ignored. It is checked when `host()` is called: a line that is not a key fails the call, naming the host. When it is given, the host's key must be one of them, and `known_hosts` is not read for that host nor written. `host_key` is an argument of `host()` only, in the fleet as well as at runtime, never of `group()`: a key belongs to one host. `sidera fleet show` prints the SHA256 fingerprints.

`jump` of a runtime `host()` names a host of the fleet, or is a `Host` value, such as another host made at runtime: a lab VM made by the course, then the containers inside it, reached through it.

```python
vm = host("lxd", address = "10.254.0.20", user = "deploy", host_key = vm_key)
db = host("db-a", address = "10.60.1.10", user = "deploy", host_key = db_key, jump = vm)
```

A fleet source may supply a host's keys too: `host_keys` of a host in its answer to `List` (section 9), in the same format, under the same rules and the same limit on their number. They are checked when the fleet is built: a line that is not a key fails the build, naming the plugin and the host. A source supplies them only when it reads them through a channel other than the network SSH uses, such as a hypervisor's API; a source that has no such channel leaves them empty, and the host is checked against `known_hosts`.

A fleet source that knows a host but has no address for it, such as an instance still starting, says so with `unreachable` in its answer: the reason, at most 512 bytes, and no address. The host is in the fleet, and `sidera fleet show` lists it with its reason. The engine never dials it, and never falls back on its name. Each operation on it fails with `kind = "unreachable"`, naming the host, the plugin and the reason, and counts towards `max_fail` as any unreachable host does. The other hosts run, as do operations that do not need the host, such as calls of a plugin's API. A host given both an address and `unreachable` fails the fleet build, naming the plugin and the host.

## 6. Operations

An operation is a typed, named effect exported by a plugin as `namespace.name`. Calling it from Starlark validates the arguments, routes the call to the plugin, waits for the result, validates the output and returns a `Result`. Operations are the only way a program changes or observes the world.

### Kinds

| Kind | Runs where | Host argument | Example |
| --- | --- | --- | --- |
| `target` | On a host, via engine-executed scriptlets over SSH | Required, first positional | `pkg.package(h, name = "nginx")` |
| `api` | In the plugin process, against a remote API | None; takes an Endpoint, first positional | `openstack.server(os, name = "web-03", ...)` |
| `local` | In the plugin process, no remote effect | None | `crypto.keypair(type = "ed25519")` |

### API connections: endpoints

An `api` operation acts on an **endpoint**: one authenticated connection to one API, the counterpart of a `Host` for target operations. A plugin that offers `api` operations exports a `connect` operation that makes one:

```python
os = openstack.connect(auth_url = "https://keystone.example.org:5000/v3",
                       project = "web", user = "deploy",
                       password = secret("vault:kv/openstack/web#password"))
vm = openstack.server(os, name = "web-03", flavor = "m1.small", image = "debian-12")
```

- **No call at construction.** `connect` validates its arguments against the plugin’s schema and returns an `Endpoint` holding the configuration and the secret references. It makes no network call and resolves no secret.
- **Opened on first use.** The first `api` operation on an endpoint opens it: the engine resolves its secrets and calls the plugin’s `Connect` (section 9), which authenticates and keeps the session. Every later operation on that endpoint, from any task, reuses the session. Check mode opens endpoints too, because predicting a change needs the current state.
- **Always explicit.** Every `api` operation takes its endpoint as the only positional argument, as target operations take their host. An endpoint of another plugin is refused before any plugin is called.
- **Closed at run end.** The engine calls `Disconnect` for every open endpoint when the run ends. A plugin renews expired tokens within the run by itself.
- **Secrets stay out of results.** The resolved credentials live only inside the plugin’s process, for the run. They never appear in an operation result, an event or the run record.

An API reachable only from a target’s network is called through that host: the plugin runs the request as a scriptlet through the Executor (section 9), like `file.download(via="target")`. The host’s network makes the call, and the engine still owns the SSH side.

### Calling convention

```python
r = pkg.package(h, name = "nginx", version = ctx.params.nginx_version, state = "present",
                _timeout = "5m", _become = True)
```

- The host (for `target` operations) is the only positional argument; everything else is keyword-only.
- Engine-level options use a leading underscore and are the same for every operation: `_timeout`, `_become` (bool or user name; without it, the user of `h.as_user(name)`, if the host was given so), `_name` (label shown in output), `_check` (force check mode for this call).
- A call blocks the calling Starlark thread until the result is in. Concurrency comes from running *callers* concurrently (section 7), not from asynchronous operations.
- On failure the call raises, aborting the current task. Wrap it in `attempt()` to receive an `Outcome` instead.

### Lifecycle of one call

1. **Validate** arguments against the input schema.
2. **Check** — the plugin inspects current state and returns `changed` plus an optional structured `diff`.
3. **Apply** — only if mode is `apply` and `changed` is true. The plugin makes the change and returns the output record.
4. **Validate** the output against the output schema; redact secrets; emit events.

Plugins may merge check and apply into one round trip when they can do so safely (manifest flag `fused_check`), but must still report `changed` and `diff` accurately.

In `check` mode, output fields the plugin cannot predict (marked `known_after_apply`, such as a new VM’s address) hold an **Unknown** value. Unknown flows through the program like any value: strings formatted from it, and records or collections that contain it, are Unknown too. An operation called with an Unknown argument is not sent to its plugin; its result reports *would run, inputs unknown* with `skipped = True`, and its own outputs are Unknown. A check run therefore shows everything downstream of a resource that does not exist yet, instead of stopping at it. Branching on an Unknown (`if`, comparison, `len`) is an error naming the field it came from; `is_known(v)` lets a program test for it explicitly. The details, and the limits Starlark sets on them, are in [sidera-simulate.md](sidera-simulate.md).

### Idempotency contract

Every operation has one of three marks in its manifest (`sidera-operation-marks.md`): it **reads**, and changes nothing; it **ensures** a state, and is safe to repeat; or it **acts** each time. An operation that ensures must satisfy: apply followed by check reports `changed = false`. The plugin SDK ships a conformance harness that runs each operation twice against a test container and fails if the second run reports a change. Operations that act (`cmd.run`, `service.restart`) are declared `idempotent: false`, always report `changed = true` when applied, and are skipped in `check` mode with `skipped = true`.

### Built-in namespaces

The binary embeds a `std` plugin (same protocol, in-process) so a fresh install is useful and the transport is testable without external plugins:

| Namespace | Operations | Needs on the target, beyond the required tools |
| --- | --- | --- |
| `cmd` | `run` (a list of arguments, no shell), `sh` (a script), `raw` (a command line for the login shell, without `srlib`), `query` (a script that only looks: never a change, and it runs in check mode), `ensure` (a script that runs only if a check fails, and the check must succeed after it); `sh`, `query` and `ensure` take the script as text or as a file of the project | none |
| `file` | `content`, `copy`, `tree`, `directory`, `link`, `absent`, `attrs`, `stat`, `read`, `fetch`, `find`, `line`, `block`, `replace`, `tempdir`, `download`, `unpack` | a checksum tool; `tar` or `unzip`, and the decompressor, for `unpack`; `tar`, `find`, `xargs` and `stat` for `tree` |
| `user` | `user`, `group`, `authorized_keys` | `setpriv` or `su` for the keys of another user; `useradd` or BusyBox `adduser`; changing a user needs `usermod`; FreeBSD has `pw` |
| `pkg` | `package` | one of apt, dnf, yum, apk, zypper, pacman; pkg, pkg_add, pkgin |
| `service` | `service`, `restart`, `reload` | systemd, OpenRC, SysV init, runit, or the rc.d of FreeBSD, OpenBSD and NetBSD |
| `facts` | `gather` (`os`, `hardware`, `net`, `mounts`, `packages`, `services`), `getent`, `tools` (which of the tools a module declares a host has) | none |
| `conn` | `ping` | none |
| `system` | `hostname`, `reboot`, `sysctl`, `mount` | none; `findmnt`, if it is there, judges a line of `fstab` |
| `disk` | `list`, `partitions`, `volume_group`, `volume`, `filesystem` | `blkid`, `wipefs`, `lsblk` and `flock` of util-linux; `sfdisk`, `lvm`, `mkfs.ext4`, `resize2fs`, `mkfs.xfs`, `xfs_growfs`, `mkswap` for what needs them |
| `http` | `get` (changes nothing), `request` | none: they run on the controller |
| `local` | `read` (a file of the project, with `src`, as text; it changes nothing), `write` (a file of the project, with `dest`, `content`, `mode` and `overwrite`), `ssh_key`, `password`, `ca`, `certificate` (made in the project if missing, `sidera-lifecycle.md` §3) | none: they run on the controller |

**Files of the project.** `local.write(dest = ".state/known_hosts", content = text, mode = "0644", overwrite = True)` writes text to a file of the project, which is how a course leaves what later runs and tools read, such as the host keys of machines it has made. `dest` is relative to the project's directory and stays inside it: an absolute path, `..`, or a symbolic link that leads out is refused (`local_file`). Missing directories are created with mode `0700`. The file is written to a temporary file next to it and renamed, so a reader never sees half of it. It replaces a file only when the course says so: without `overwrite = True` (the default is `False`), a file at `dest` whose content or mode differ fails the call (`local_file`, naming the file) and is left as it was. A file with the same content and mode is no change either way, so a second run passes. When it writes, the diff shows the content. `content` is text up to 16 MiB, not a `secret`: secrets are not written to the controller's disk. Replay returns the recorded result and does not write again.

**Preflight.** An operation that needs something of the host (root, a tool, a group, a directory) checks it before the first change. If it is missing, the operation fails with `permission`, `missing_tool` or `precondition`, names what is missing and what provides it, and leaves the host as it was: on BusyBox, "changing the shell of user bea needs usermod, which is not installed: Alpine has it in the package shadow". In check mode the same finding is a warning, because an earlier step of the program may be what provides it.

An operation belongs here if it works on any POSIX target, a typical server needs it, and its interface depends on no distribution; the others are first-party plugins (section 9). `sidera operation show file.content` prints the arguments of one. What holds for all of them:

- **Paths.** A path on a host is absolute; a path on the controller starts at the project root. Writing through a symbolic link is refused with `kind = "precondition"`: the program names the file itself. So is a write by root where another account could interfere, such as `/home/bea`: there, use `_become = "bea"`.
- **Scripts.** `cmd.sh`, `cmd.query` and `cmd.ensure` take a script as text, or with `src` as a file of the project, which is streamed and never copied to the disk of the host. A script of more than one line, or with a backslash, belongs in a file: it gets syntax highlighting and `shellcheck`, and no second level of escapes. Its name starts with the one of the program that uses it: `cis/setup_apparmor.sh` for `cis/setup.star`. A file for `cmd.ensure` defines two functions, `check` and `apply`, and whatever they share; both get the same arguments, and the same environment (`env`, and `secret_env` for secrets, as in `cmd.sh`). The engine calls `check`, then `apply` if it fails, then `check` again; a file without both is refused with `invalid_argument` before anything runs. Values reach a script as arguments or environment variables only: a script is not a template. Events and errors name the file, and `course preflight` reports a file that is not there.
- **Attributes.** `mode` is a string of octal digits. A mode, an owner or a group that is not given stays as it is; new files get 0644 and new directories 0755.
- **Edits happen on the controller.** `file.line`, `file.block` and `file.replace` read the file, change its text here and write it back with the checksum of what they read. If the file is another one by then, they fail with `kind = "concurrent_modification"` and write nothing. `file.content` does the same, and takes an `if_sha256=` of the program’s own. Expressions are RE2. An expression of `file.replace` that matches its own replacement is refused, because every run would change the file again.
- **Downloads are checked.** `file.download` needs `sha256=`, or an explicit `insecure = True`. With `via = "controller"`, the default, the controller downloads and sends on, so the host needs no network access; with `via = "target"` the host downloads by itself.
- **Archives.** Stage uploads and decompression privately under /tmp, check upload space and clean up on all normal returns. Check decompression before extraction. `file.unpack` needs `creates=`, a path the archive brings: what tells an unpacked archive from a missing one. `host_src` names an archive already on the host, such as one `file.download` brought, instead of a project file in `src`: it is extracted in place and kept.
- **Secrets** have arguments of their own (`secret_data`, `secret_env`, `secret_headers`, `password_hash`), and no diff shows them. Secret headers are dropped when a server redirects to another one.
- **Temporary directories** of `file.tempdir` are removed when the run ends, whether it succeeds or not.
- **Reboots.** `system.reboot` needs root, compares the boot ID, and fails with `kind = "timeout"` if the host is not back in time.

**Facts are never gathered implicitly.** A program that needs the OS family calls `facts.gather(h, subsets = ["os"])` and uses the returned record. Plugins that need facts internally (e.g. `pkg` choosing a package manager) obtain them through the feature-test layer (section 10), not through program state.

## 7. Concurrency and failure

Concurrency is expressed with four builtins. Each takes a function (usually a nested `def`) as its body; the body's parameters and return value are the only way data enters and leaves it.

| Builtin | Shape | Returns |
| --- | --- | --- |
| `parallel(hosts, body, limit=, max_fail=, fail_fast=)` | `body(h)` once per host, all at once (capped by `limit`) | `Fanout` |
| `serial(hosts, body, batch=, max_fail=, pause=)` | Hosts split into batches; batches run one after another, hosts in a batch in parallel | `Fanout` |
| `spawn(fn, *args, **kwargs)` | Starts `fn` concurrently with the caller | `Future` |
| `join(futures, max_fail=)` | Waits for every future | list of values, in the order given |
| `approve(message, timeout=, second_person=)` | Asks a person whether to go on, in the main task while nothing else runs ([sidera-approve.md](sidera-approve.md)) | who approved, and their comment |

### Fan-out: `parallel` and `serial`

```python
def install(h):
    pkg.package(h, name = "nginx", state = "present")
    return file.content(h, path = "/etc/nginx/conf.d/app.conf",
                        data = template.render(CONF, port = h.vars["http_port"]))

res = parallel(web, install, max_fail = "10%")
reload_targets = res.ok().filter(lambda h: res[h].value.changed)
serial(reload_targets, lambda h: service.reload(h, name = "nginx"), batch = 1)
```

`batch` accepts an integer, a percentage string or a list (`[1, "25%", "100%"]`, canary-style). `pause` waits between batches (bounded, e.g. `"30s"`).

A `Fanout` is a `PerHost` of `Outcome` values with helpers: `ok()` and `failed()` return `HostSet`s; `values()` returns the successful values in fleet order; `res[h]` is that host's `Outcome`. **Failed hosts are never silently dropped**: if later stages should only touch survivors, the program says `res.ok()`. Each `Outcome` is in one of four states: `ok`, `failed`, `cancelled` (a failure policy stopped the body before it ended) or `skipped` (the body never started). Only `failed` counts against `max_fail`.

### Failure policy

| Setting | Default | Effect |
| --- | --- | --- |
| `max_fail` | `0` | Number or percentage of hosts allowed to fail (a percentage rounds down: `"10%"` of 9 hosts allows none); exceeding it makes the builtin raise *after* running bodies finish |
| `fail_fast` | `False` | On the first failure beyond `max_fail`, stop starting new bodies; running operations finish their current scriptlet, then their bodies are cancelled |
| `serial(..., max_fail=)` | `0` | Evaluated per batch and cumulatively; a breach stops further batches (rolling-update safety) |

Cancellation is cooperative: the engine never kills a scriptlet midway unless the operation's deadline expires, in which case the SSH session is closed and the result is `error.kind = "timeout"` with `state_unknown = True`.

### Fork and join: `spawn` / `join`

For heterogeneous work that should overlap — typically provisioning several tiers at once — use futures:

```python
db_f  = spawn(provision_db, ctx.params.env)
web_f = spawn(provision_web, ctx.params.env, count = 3)
db, web = join([db_f, web_f])
configure_app(web, db_endpoint = db.endpoint)
```

A `Future` must be joined in the function that created it; the resolver rejects programs where a future escapes (is returned or stored) without being joined. If a spawned task fails, `join` raises its error unless `max_fail` allows it, in which case the failed position holds an `Outcome` with `ok = False`.

### Limits and per-host serialisation

- `--forks N` (default 50) caps concurrently executing operations across the run, independently of how many Starlark tasks exist.
- At most one `target` operation runs on a given host at a time (a per-host lock), so nested fan-outs cannot make two package managers fight. A plugin may declare an operation `host_concurrent: true` to opt out (e.g. read-only `file.stat`).
- Nesting is allowed: a `parallel` body may call `spawn` or another `parallel`. All tasks share the global limits.

### Ordering guarantees

Within one task, operations happen in program order. Across tasks there is no ordering except what `join` and the return of `parallel`/`serial` impose. Results are always presented in fleet order, regardless of completion order.

## 8. Passing data between tasks

Data moves through exactly three channels: function arguments, return values, and the `PerHost`/`Fanout` maps that fan-out builtins return. There is no global mutable namespace, no fact cache and no variable precedence. If a value is used somewhere, the code shows where it came from.

### Rules

1. An operation's inputs are its arguments; its outputs are `Result.out`. Nothing else is read or written.
2. A task body receives what it needs as parameters or closure captures (frozen); it hands back what others need as its return value.
3. Cross-host data is an ordinary value: compute it in one stage, pass it into the next.
4. Module globals are constants (frozen after load); they cannot accumulate state across calls.

### Example: cross-host dependency

```python
def main(ctx):
    inv = ctx.fleet
    dbs, web = inv.group("db"), inv.group("web")

    # Stage 1: learn the primary's address. Explicit gather, explicit pick.
    db_facts = parallel(dbs, lambda h: facts.gather(h, subsets = ["net"]))
    primary = dbs.filter(lambda h: h.vars["pg_role"] == "primary")[0]
    db_ip = db_facts[primary].value.out.net.primary_ipv4

    # Stage 2: the address is a plain argument to the web tier.
    def configure(h):
        return file.content(h, path = "/etc/app/db.conf",
                            data = "host=%s\n" % db_ip)
    conf = parallel(web, configure)

    # Stage 3: "handler" = an explicit condition on returned data.
    changed = conf.ok().filter(lambda h: conf[h].value.changed)
    serial(changed, lambda h: service.restart(h, name = "app"), batch = "50%")
```

### Ansible concepts and their Sidera equivalent

| Ansible | Sidera | What becomes explicit |
| --- | --- | --- |
| `hosts:` on a course | `parallel(inv.select(...), body)` | Which hosts, how many at once, failure tolerance |
| `register:` | Assignment: `r = op(...)` | The variable's scope is the Starlark scope |
| `set_fact` / hostvars | Return a value from the body; read it from the `Fanout` | Who produces and who consumes the value |
| Fact gathering | `facts.gather(h, subsets=)` | When facts are collected and which ones |
| `loop:` / `with_items` | `for` | Nothing hidden: it is a loop |
| `when:` | `if` | Same |
| Handlers / `notify` | `if r.changed:` or filter a `Fanout` by `changed` | When and where the reaction runs |
| `delegate_to` | Call the operation with a different `Host` | Which host acts |
| `run_once` | Call outside the fan-out | Same |
| Roles | Functions in a module, loaded with `load()` | Inputs are parameters, not defaults files |
| Variable precedence (22 levels) | Fleet merge (host over group, conflicts fail) + `PARAMS` | One rule, inspectable with `sidera fleet show` |
| Tags | Several entry points: `sidera course apply main.star:deploy` runs `def deploy(ctx)` | Selection is a function name, not a cross-cutting label |
| `serial:` | `serial(hosts, body, batch=)` | Rolling behaviour is local to the call |
| `ignore_errors` / `rescue` | `attempt(fn)` returning `Outcome` | The recovery path is code |

### Structured returns for reusable modules

Reusable modules should return records, not raw `Result`s, so callers depend on a stable interface:

```python
WebState = record("WebState", config_changed = "bool", version = "string")

def deploy_web(h, version):
    p = pkg.package(h, name = "nginx", version = version)
    c = file.content(h, path = "/etc/nginx/nginx.conf", data = render_conf(h))
    return WebState(config_changed = c.changed, version = p.out.installed_version)
```

## 9. Plugin protocol

Plugins are separate executables launched by the engine with HashiCorp `go-plugin` in gRPC mode. A plugin exports one or more namespaces of operations, optionally a fleet source, and calls back into the engine to run commands on hosts. Because the wire protocol is gRPC, plugins can be written in any language; the official SDK is Go.

### Handshake and discovery

- Handshake: `go-plugin` magic cookie `SIDERA_PLUGIN`, protocol version `1`. A protocol mismatch refuses the plugin with a message naming both versions.
- Location: `$XDG_DATA_HOME/sidera/plugins/<name>/<version>/<os>_<arch>/`.
- `sidera.lock` (JSON, written by the commands; an empty file pins nothing) pins every plugin by name, version and SHA-256 of the binary, one hash per platform. The engine refuses to start an unpinned or mismatched plugin. `sidera plugin install NAME@VERSION FILE` installs a binary, runs it once to check that its manifest has that name and version, and pins it; `sidera plugin lock` pins installed plugins for this controller’s platform.
- A plugin starts in the project's directory, where the paths of its `project_file` arguments start, with an empty environment, and the gRPC connection uses mutual TLS with certificates made for that one process.
- A namespace may be provided by exactly one plugin; a collision fails at startup.

### gRPC services

| Service | Implemented by | RPCs |
| --- | --- | --- |
| `Provider` | Plugin | `GetManifest`, `Configure`, `Check`, `Apply`, Connect, Disconnect, `Shutdown` |
| `FleetSource` | Plugin (optional) | `List(config) → hosts, groups`; a host may carry its keys (section 5) |
| `SecretSource` | Plugin (optional) | `Resolve(backend, location) → value, lease`, `Release(leases)` at the end of a run (`sidera-secret-sources.md` §2) |
| `Executor` | Engine, exposed to the plugin through the `go-plugin` `GRPCBroker` | `Exec`, `Put`, `Get`, `Features` |
| `Events` | Engine, via broker | `Emit(progress / log / warning)` |

### Manifest

`GetManifest` returns, for each operation: namespace and name, kind (`target`, `api`, `local`), input and output schemas (section 4 types, encoded as a `Schema` protobuf message), its mark (`effect`) and flags (`claimed`, `changes_controller`, `fused_check`, `host_concurrent`, `requires_become`), default timeout, and documentation strings; and the secret backends the plugin serves, if any. `sidera operation show pkg.package` renders it; the LSP integration uses it for completion and type hints.

### Values on the wire

Arguments and results travel as a generic `Value` message (a tagged union mirroring the schema types), not as per-operation generated protobufs. This lets the engine validate generically and lets plugins evolve without engine rebuilds. `Secret` values travel in a separate `secrets` map keyed by field path and are never placed in `Value`.

### The Executor callback

The engine owns SSH. When it invokes `Check` or `Apply` on a `target` operation, the request carries a **host handle**: an opaque token valid only for that host and only for the duration of that call. The plugin uses it with the `Executor` service:

| RPC | Purpose |
| --- | --- |
| `Exec(handle, name, script, args, interpreter, stdin, env)` | Run a scriptlet; returns exit code, stdout, stderr and parsed protocol records (section 10) |
| `Put(handle, path, mode, owner, stream)` / `Get(handle, path)` | Transfer files atomically (write to a temporary file, check, rename) |
| `Exec(..., at_end = true)` | Leave a scriptlet for the end of the run, last first; a failure is then a warning |
| `Features(handle, names)` | Return cached feature-test results (`bash`, `systemctl`, `apt-get`, `sha256sum`, ...) |

The user a request runs as is not in it: the call decides (`_become`, or `requires_become` in the manifest), so a plugin cannot escalate on its own. A handle belongs to one plugin, and when its call ends the engine stops the requests still running under it before the host is free for the next operation.

Consequences: plugins never see SSH keys, passwords or `sudo` credentials; every command a plugin runs on a host appears in the engine's event stream; a plugin cannot reach a host the program did not hand it.

### Endpoints

Plugins that offer `api` operations implement two more `Provider` RPCs:

| RPC | Purpose |
| --- | --- |
| `Connect(endpoint_id, config, secrets)` | Authenticate and keep a session for the endpoint; called once per endpoint per run, on first use |
| `Disconnect(endpoint_id)` | Release the session; called when the run ends or the plugin is stopped |

`Check` and `Apply` of an `api` operation carry only the `endpoint_id`, never the configuration or the secrets again. The engine serialises `Connect` per endpoint, so parallel tasks that reach a new endpoint at once open it once. A failed `Connect` fails every operation waiting on that endpoint with `kind = "endpoint_unreachable"`, naming the endpoint; the next operation tries again.

Plugins make their API calls from their own process on the controller. Their network settings (proxy, CA bundle, timeouts) come from `plugins.<name>` in `sidera.yaml` through `Configure`: plugins do not inherit the user’s environment.

### Who holds connections and credentials

|  | Target operations (SSH) | API operations |
| --- | --- | --- |
| Opens the connection | Engine, one per host, shared by every operation on it | Plugin, one session per endpoint, shared by every operation on it |
| Holds the credentials | Engine only (keys, certificates, agent, become password) | Engine resolves them; the plugin uses them inside `Connect` |
| The plugin receives | A host handle valid for one call | The endpoint’s resolved secrets, once per run |
| Traffic | Controller to target over SSH | Plugin process to the API over HTTPS |
| A faulty plugin can | Only run what it asks the engine to run, all of it in the event stream | Do whatever its endpoints’ credentials allow |

An API plugin is therefore trusted with the credentials of its endpoints. Pinning by hash in `sidera.lock`, secrets delivered only for endpoints the program creates, and short-lived tokens (section 15) limit that trust; they do not remove it.

### Threat model

| Threat | Mitigation | Residual risk |
| --- | --- | --- |
| The binary of a plugin is replaced | Its SHA-256 is checked against the lockfile before every start | Someone who can write the plugin directory can swap the file between the check and the start; they already run as the operator |
| A malicious plugin is installed | Installing is explicit, one file at a time, and the lockfile shows in review | `plugin install` runs the binary to read its manifest. A plugin is code with the operator’s rights: nothing sandboxes it |
| A plugin reaches a host it was not given, or after its call | Random handles, one per call, valid for one plugin and one host, revoked when the call ends | Within its call, a plugin does what it wants on that host; every request is in the event stream |
| A plugin reads the operator’s secrets | Empty environment; secrets are resolved by the engine for the arguments declared `secret` only | It can still read the operator’s files |
| A plugin echoes a secret | Values are registered with the redactor before they are sent; a generated secret is registered before its result is used | A value the plugin transforms (encodes, splits) is not recognised; values under 4 bytes are not masked |
| A manifest or a result is malformed or hostile | Schemas are checked when the plugin starts, results against them; nesting and message sizes are bounded; fuzz targets | |
| A plugin crashes or hangs | The call fails with `kind = "plugin"`, or at its deadline with `timeout` | Later calls to a crashed plugin fail too: it is not restarted within a run |

### First-party plugins

What does not belong in the core is released on its own, each plugin with its own conformance tests: those for LXD, OpenStack, Vault and SOPS. A plugin is for work on the controller, with a protocol or a library. What only writes files and runs commands on a host is a module of the library: `debian`, `redhat`, `jobs` and `firewall` (`sidera-ansible-gaps.md` §2).

### Plugin SDK (Go)

```go
type PackageIn struct {
    Name    string `sidera:"name,required"`
    Version string `sidera:"version"`
    State   string `sidera:"state,enum=present|absent|latest,default=present"`
}
type PackageOut struct {
    InstalledVersion string `sidera:"installed_version,known_after_apply"`
}

// listed in sdk.Plugin{Namespaces: ...Operations}, which main passes to sdk.Serve
var Package = sdk.TargetOp[PackageIn, PackageOut]{
    Name: "package", Effect: sdk.Ensures,
    Check: func(ctx sdk.Ctx, h sdk.Host, in PackageIn) (sdk.Plan[PackageOut], error) { ... },
    Apply: func(ctx sdk.Ctx, h sdk.Host, in PackageIn, p sdk.Plan[PackageOut]) (PackageOut, error) { ... },
}
```

The SDK derives schemas from struct tags, embeds scriptlets with `embed.FS`, and ships the idempotency conformance harness (section 6) that runs against LXD or container targets.

## 10. Remote execution

The engine reaches targets over SSH and runs short POSIX `sh` programs (scriptlets) fed on standard input. Nothing is installed on the target and nothing is left behind by default. A module's own scripts may use `sh`, its builtins and the required utilities below, and what the module declares in `TOOLS` (section 3). Richer tools are used when a feature test finds them; otherwise a shim emulates them or the operation fails with a precise `missing_tool` error.

### Target requirements

| Tier | Requirement | Used for |
| --- | --- | --- |
| Required | `sshd`; a POSIX `sh` at `/bin/sh` (dash, busybox ash, bash, ksh); POSIX utilities `cat` `printf` `mkdir` `rmdir` `mv` `rm` `chmod` `chown` `ls` `sed` `awk` `od` `dd` `cut` `id` `date` (with `+%s`) | Everything |
| Required for privilege escalation | `sudo` or `doas` | `_become` |
| Optional, detected | `bash`, `sha256sum`/`shasum`/`openssl`, `stat` (GNU/BSD), `mktemp`, `curl`/`wget`, `systemctl`, package managers | Faster or richer paths; specific operations |

### SSH transport

- Go `golang.org/x/crypto/ssh`, no dependency on a local OpenSSH client.
- Authentication: key files with the OpenSSH certificates next to them (`FILE-cert.pub`), then ssh-agent. A key with a passphrase goes through the agent. Passwords only as `password = secret(...)` in the fleet, never on the command line. A host whose fleet names an `ssh_key = secret(...)` is offered that key and no other (`sidera-lifecycle.md` §3.1).
- Host keys: strict checking against `known_hosts` (or a CA via `@cert-authority`). `--accept-new-hostkeys` is an explicit flag, every accepted key is recorded in the first `known_hosts` file and is a warning event; a key that differs from the known one is never accepted.
- A host with `host_key` (section 5), given to `host()` or supplied by a fleet source, is checked against those keys only: the client offers only their algorithms, `known_hosts` is neither read nor written for it, and `--accept-new-hostkeys` does not apply to it. Any other key fails the connection with `kind = "unreachable"`, naming the host and the fingerprint it presented. A jump host is checked by its own `host_key`, or else by `known_hosts`.
- Jump hosts: `jump = "HOST"` on a host or a group of the fleet; the jump host may have one of its own. A group's jump host is itself reached directly. No scriptlet runs on a jump host and no lease is taken there.
- One TCP connection per host, multiplexed into SSH channels; the per-host channel cap is 8, to stay under the common `MaxSessions 10`. A connection lost between two operations is opened again; one lost during an operation fails it with `kind = "unreachable"`, because its effect is not known.
- A cancelled operation, or one past its deadline, gets SIGTERM and loses its channel. What it started as another user may outlive it.

### Invocation

Every scriptlet runs as:


```sh
/bin/sh -s        # stdin: preamble + arguments + srlib + scriptlet
```

Neither the script nor its arguments and environment appear in argv (no leaks via `ps`, no quoting hazards, no length limits). The whole program is one compound command, so a connection cut while it is sent runs nothing. When the scriptlet reads data of its own, a one-line loader takes the program off standard input first and leaves the data. The preamble sets `set -eu`, `umask 022`, `LC_ALL=C`, a fixed `PATH`, and the per-invocation protocol nonce. When the scriptlet needs `bash` it declares `interpreter = "bash"`; the engine checks the feature first and fails with `missing_tool` if absent, or uses an `sh` fallback the plugin provides.

**Privilege escalation.** The supported setup is a dedicated automation user with passwordless, narrowly scoped `sudo` or `doas` rules; the command becomes `sudo -n -- /bin/sh -s`. Password-based escalation is off by default and enabled per fleet group with `become_password = secret(...)`. The command is then `sudo -k -S -p ''`: the password is the first line of standard input, a line with the nonce follows, and the loader skips everything up to it, so that a password `sudo` did not ask for never reaches the scriptlet. Nothing is written to the target. `doas` has no such mode and needs a `nopass` rule. The password comes from the secret store and is redacted.

### srlib: the shim library

`srlib` is a POSIX `sh` function library (target size under 32 KiB) sent ahead of every scriptlet. It gives plugins one vocabulary across distributions:

| Function | Preferred | Fallbacks |
| --- | --- | --- |
| `sr_have cmd` | `command -v` | — |
| `sr_os` | `uname -s` | — |
| `sr_sha256 file` | `sha256sum` | `shasum -a 256`, `openssl dgst -sha256`, `busybox sha256sum`; else `missing_tool` |
| `sr_stat file` (mode, uid, gid, size) | GNU `stat -c` | BSD `stat -f`, parse `ls -ln` |
| `sr_mktemp [-d]` | `mktemp` | `mkdir` with a nonce-based name and `0700` (atomic) |
| `sr_replace new path` | `mv`, after `new` got the SELinux label of `path`, or the one the policy has for it (`chcon`, `matchpathcon`) | without SELinux, `mv` only |
| `sr_trusted_parent path [owner [new]]` | `stat` on every directory of the path, when root runs it (threat model) | `ls -ldn`; `readlink` or `ls -ld` for links |
| `sr_write_atomic path mode` | temp file + `sr_replace` in the same directory | — |
| `sr_fetch url dest [sha256]` | `curl`, with HTTPS-only redirects for an HTTPS URL | `wget`, BusyBox `wget`, `fetch` (FreeBSD), `ftp` (OpenBSD, NetBSD); not for HTTPS without a checksum, because `wget` cannot refuse a redirect to HTTP: `missing_tool` |
| `sr_service name action` | `systemctl`; on the BSDs `service`, `rcctl` or `/etc/rc.d/<name>` | `rc-service`, `service`, `/etc/init.d/<name>`, `sv` |
| `sr_pkg_manager` | detects `apt-get`, `dnf`, `yum`, `apk`, `zypper`, `pacman`; `pkg`, `pkg_add`, `pkgin` by the kernel | — |
| `sr_emit`, `sr_changed`, `sr_diff`, `sr_fail` | protocol output (below) | — |

Feature tests run on request (a single probe scriptlet for all the names asked), and are visible to plugins through `Executor.Features`. What a host has is remembered for the run; what it lacks is tested again, because an operation may have installed it. `srlib` is versioned and content-hashed; the hash appears in every `exec` event so a run is reproducible.

### Result protocol

Scriptlets report structured results on stdout as framed records, so arbitrary command output cannot be confused with results:

```
@@SR:<nonce> <type> <key> <byte-length>\n<value>\n
```

`<nonce>` is random per invocation; `<type>` is `out`, `changed`, `diff`, `log`, `warn` or `fail`; byte length is exact because the preamble forces `LC_ALL=C`. Any stdout outside records and all stderr are captured as raw output (size-capped, default 1 MiB, with truncation flagged). Exit codes: `0` success, `1` failure, `3` missing tool, `4` precondition failed, others unexpected.

Example scriptlet fragment of a `file.content` check:

```sh
dest=$1 want_sum=$2
if [ -f "$dest" ]; then
  have_sum=$(sr_sha256 "$dest")
  [ "$have_sum" = "$want_sum" ] || sr_changed true
else
  sr_changed true
fi
sr_emit out sha256 "${have_sum:-}"
```

### File transfer

`Put` streams content over an SSH channel into `cat > tmp` and renames atomically after verifying the checksum, so neither `scp` nor `sftp` is required. SFTP is not used: in the lab, `cat` moves 64 MiB in under half a second. The file is not flushed to disk (`fsync` has no POSIX command): a crash of the target right after the rename can lose it. Unchanged files (same checksum, mode, owner) are not transferred.

### Host lease

Before its first operation on a host, a run takes a lease there, so that two controllers never configure the same host at once.

- **Mechanism:** the directory `/tmp/.sidera-lease`, whose `holder` file has the run ID, the controller’s identity and an expiry (10 minutes, by the target’s clock). A lease that is free or expired changes hands through a claim: a file named after the holder it replaces, which the shell’s `set -C` (an exclusive create) gives to one controller only. `mkdir` cannot decide it: the one of uutils, the default in Ubuntu 26.04, reports success to several callers that race for one directory.
- **Conflict:** a run that finds a live lease fails that host with `kind = "host_leased"`, naming the holder; the host counts against `max_fail` like any failure.
- **Expiry:** the run renews its leases while it works; an expired lease (a crashed controller) is taken over and reported as a warning event. If a renewal fails, the next operation takes the lease again or fails. A lease that another user left is not written to, since its files may be links: the error asks to remove it.
- **Cancelled calls:** the scripts that take and release a lease ignore the signal that ends the script of a cancelled call, since they end in a moment. A host that stops while a lease is taken can still keep half of it, if its `/tmp` outlives the stop: the error then asks to remove it.
- **Cleanup:** leases are removed when the run ends, so nothing stays on the target.
- **Opt-out:** `--no-lease` skips the mechanism for hosts the operator knows to be exclusive.

### Threat model

| Threat | Mitigation | Residual risk |
| --- | --- | --- |
| Another account controls a directory used by a root file operation | Before root writes content, uploads a file, makes a link, removes a path, or changes owner or mode, every directory of the path is checked from `/` down: it belongs to root, and no other account can write to it, else `precondition`. Links are followed if root made them. In a sticky directory such as `/tmp`, root may make or replace a file of its own and remove any file, but not give one to somebody else. Before `file.absent` removes a tree with an `rm` other than the one of GNU, root takes over its directories, from the top down, so that nobody can put a link in the place of one. For files in the directory of a user, `_become` takes the name of that user | A group of the system (number below 1000, except 100) may write to the directory, as `syslog` in `/var/log` on Ubuntu: its members are trusted. Access control lists are not read. Extraction needs a trusted archive and a trusted tree below the destination |
| Another account swaps a directory for a link, or adds a second name of a file of root, in a tree that root changes with `file.attrs(recurse = True)` | Root first takes the directories over from the top, works when nobody else can write there, and hands them back from the bottom; links are neither followed nor changed; a file with another name is refused | A call that is killed leaves directories with root until the next run |
| Someone stands between the controller and a host | Strict host keys or a host CA, also through jump hosts (the session is end to end); no fallback to SHA-1 signatures | `--accept-new-hostkeys` trusts the first answer of a host without a known key |
| A course writes outside its project, such as `~/.ssh/authorized_keys`, or replaces a file of it by mistake | `local.write` resolves `dest` inside the project's directory (Go's `os.Root`): absolute paths, `..` and symbolic links that lead out are refused; values typed `secret` are refused; an existing, different file is replaced only with `overwrite = True` | A course that says `overwrite = True` can replace any file of its own project, its programs included |
| Somebody reads the keys and passwords that `local.ssh_key`, `local.password` and `local.ca` keep in the project | Files `0600` in directories made `0700`, tightened if they were wider; their contents are in no output, diff, event or error; the private keys of hosts are made on the hosts | They are not encrypted: a project that needs that uses a secret source instead. A file that is committed to Git by mistake is out: the modules of the library write a `.gitignore` |
| A host that was taken over asks for a certificate in the name of another | `local.certificate` takes a public key only, not a signing request; the names come from the course | Whoever controls the host has a certificate for the host's own name until it ends: there is no revocation |
| A course supplies the wrong key for a host it made | `host_key` replaces `known_hosts` for that host only, and only for the run; the key is read where the course says, typically through the hypervisor | The key is as trustworthy as the channel it was read from: one read over the same network as the session proves nothing |
| A fleet source supplies the wrong key for a host | The keys replace `known_hosts` for that host only, and only for the run; the plugin is pinned by hash in `sidera.lock`; `sidera fleet show` prints the fingerprints and where they came from | A plugin that supplies keys vouches for its hosts: it can point a host's name at a machine of its choice. The keys are as trustworthy as the channel the plugin read them through |
| A fleet plugin that was taken over names a secret of the project as the password of a host of its own | It sends references only, never values, and only those that `sources.NAME.secrets` allows: none by default; a prefix ends where a name does, and `..`, `%` and `\\` are refused | It gets the secrets that the project allows it, and the password of a group of `fleet.star` that it puts its host in |
| A target forges the results of a scriptlet | Records carry a random nonce per invocation; sizes are bounded; the parser has a fuzz target | Root on a target can answer anything about that target |
| The output of a command looks like a record | The nonce; records travel on their own descriptor up to the end of the pipe | |
| Other users of the target read arguments or passwords | Everything goes through standard input, nothing through argv or files | The `environ` of a process is readable by its own user and root |
| A local user plants files in `/tmp` | The lease is written only in a directory of the login user; temporary files come from `mktemp`, next to their destination | A local user can create the lease directory first and keep runs off the host until it is removed |
| A host is worked on by two runs | The lease | It is advisory: `--no-lease`, other tools and people are not held by it. A controller suspended for longer than the lease can come back and find that another took over: its next operation fails |
| The password of `sudo` leaks | It is read only for hosts that have a `become_password`, redacted before use, and sent first on standard input | |
| A host changes a file while an operation edits it | The write carries the checksum of what was read, compared right before the rename | A change in the instant between the two is lost |
| A download is replaced on its way | `sha256=` is required, and checked before the file is put in place | `insecure = True` accepts anything |
| A name given to an operation is read as an option or as shell | Names of users, packages and services are checked against a pattern; values reach scriptlets as arguments, never as text | `cmd.sh` and `cmd.raw` run what the program builds |
| An archive writes outside its destination | Archives come from the project, not from the host | `tar` and `unzip` of the target decide about hostile names |
| A jump host is taken over | It only forwards an encrypted channel; the engine logs in on the target itself, and never forwards the agent | It can cut the connection |

## 11. Output

Every run produces one ordered stream of structured events. Terminal output, CI logs, the persistent run record and external telemetry are all renderings of that stream; nothing is printed that is not also an event.

### Task tree

Each unit of concurrent work has a stable, hierarchical task ID derived from the program structure, e.g. `main/parallel@main.star:42/web-01` or `main/spawn@main.star:57#1`. Events carry the task ID, so any line of output can be traced to a call site and a host, and two runs of the same program produce comparable IDs. A `spawn` is always numbered by its occurrence within its task (`#1`, `#2`, …); a `parallel` or `serial` is numbered only from its second occurrence at the same call site (`parallel@main.star:42#2`), as when it sits in a loop. A task’s body is sequential, so these counters, and the position of each operation call within the task, do not depend on goroutine scheduling.

### Event types

| Event | Key fields |
| --- | --- |
| `run.start` | run ID, program and module hashes, params, `--limit`, mode, engine and lockfile versions |
| `fleet.built` | host count, groups, sources, runtime-created hosts (later) |
| `host.connect` | host, key exchange, type of the host key, whether the exchange is post-quantum (`sidera-post-quantum.md`) |
| `task.start` / `task.end` | task ID, parent, call site, host set size, failure policy, outcome counts |
| `op.start` / `op.end` | task ID, host, `namespace.name`, redacted arguments, `changed`, `skipped`, `diff`, typed `out`, error, duration |
| `script` | the text of a scriptlet, with its name and hash: once per run and plugin, before the first `exec` that names it (`sidera-serve-commands.md`) |
| `exec` | host, plugin, scriptlet name and hash, `srlib` hash, interpreter, arguments, names of the variables, size of the standard input, become user, exit code, duration, truncated stdout/stderr; or a file written or read, a search for tools, a wait |
| `request` | a request that an operation made to a service, with its answer, by `type`: `http`, `grpc`, `text` (`sidera-plugin-requests.md`) |
| `log` / `warn` | from `log.*` in Starlark, from plugins (`Events.Emit`) or from scriptlet `log`/`warn` records |
| `run.end` | totals per host (ok, changed, failed, skipped, unreachable), duration, exit code, `main` return value |

All events share `ts`, `seq` (monotonic), `run_id` and `task_id`. The schema is versioned (`event_schema: 1`) and published as JSON Schema.

### Renderers and sinks

| Flag | Output |
| --- | --- |
| `--output human` (default on a TTY) | Live tree of tasks; per-host lines collapse when `ok`, expand with diff when `changed`, expand with error and the failing scriptlet's stderr when `failed`; final recap table. Control characters in text from hosts are shown, not sent to the terminal; `NO_COLOR` is respected |
| `--output plain` (default otherwise) | Line-oriented, no cursor control, suitable for CI logs |
| `--output json` | JSON Lines on stdout, one event per line |
| `--events-file path` | JSON Lines copy regardless of `--output` |
| `--otel` | OpenTelemetry traces: run = trace, task = span, op = child span, exec = event |

### Run record

Each run writes `.sidera/runs/<run_id>/` containing `events.jsonl`, `summary.json`, the frozen fleet snapshot, effective params, and hashes of every module, plugin and `srlib` used. `sidera logbook show <run_id>` re-renders a past run; `sidera logbook diff <run_a> <run_b>` compares per-host outcomes. Retention is configurable.

Whether an interrupted run can be resumed depends on the state store (section 12). Without one, the default, a run is run again from the start: operations that ensure converge, and `sidera course simulate` shows beforehand what is left to do.

### Program output

Whatever `main` (or the selected entry function) returns is validated as a record or plain data, emitted in `run.end`, and printed by `--output json` as the run result. This lets a Sidera run feed the next step of a pipeline (e.g. the IPs of newly provisioned VMs) without scraping logs.

### Redaction

The redactor masks resolved secret bytes, any schema field typed `secret`, and fleet vars whose key matches configured patterns (default: `*password*`, `*token*`, `*secret*`, `*_key`). Masking applies to every event, diff and captured stream before it reaches any sink, including the run record.

### Exit codes

| Code | Meaning |
| --- | --- |
| `0` | Success (with `--detailed-exitcode`: success, no changes) |
| `1` | One or more failures beyond tolerated `max_fail` |
| `2` | Only with `--detailed-exitcode`: success with changes |
| `3` | Usage, configuration, lockfile, plugin or schema error before execution |
| `4` | Aborted: run deadline, step budget, or interrupt |

## 12. Durable execution

Write fleet and parameter snapshots at run exit, including handled failures, using all secrets registered during execution. An interrupted process can leave no snapshots. These files are diagnostics. Resume must request masked inputs again and resolve secret references afresh. Use sensitive parameter names or secret references from the start because earlier events cannot be retroactively masked.

*`sidera-durability.md` has the design of the PostgreSQL tier in full.*

Durable execution is optional and chosen by configuration: the same engine runs with no state store (the default) or with PostgreSQL. Only the second can resume an interrupted run; nothing else about a run differs between them.

### Tiers

| State store | Selected by | Resume | Controllers | Suits |
| --- | --- | --- | --- | --- |
| None (default) | nothing, or `--state none` | No: run again | Any number, no shared state | Laptops, CI, one-off runs |
| PostgreSQL | `--state postgres://...` | Yes, from any controller that reaches the database | One or several, sharing one database | A team’s controller, enterprise, high availability (for example Patroni with a synchronous standby) |

Turning it on is a configuration change between runs: set `state.url`, and the next run uses it. A run in flight stays as it was started.

### Configuration

```yaml
# sidera.yaml
state:
  # unset, or "none": no durable execution
  url: "postgres://sidera@db.example.org/sidera?sslmode=verify-full"
  password: "env:SIDERA_DB_PASSWORD"  # env: or file:, never inside the URL
  key: "file:/etc/sidera/state.key"   # seals step results (see Threat model)
```

`--state URL` overrides `state.url` for one run, and `--state none` turns durability off whatever the file says. The run header and `run.start` event name the tier in use.

### One code path

The scheduler and the operation layer never call DBOS directly. They call one internal interface with two implementations:

```go
type Durability interface {
    Run(ctx context.Context, run RunSpec, main func(context.Context) (Value, error)) (Value, error)
    Task(ctx context.Context, taskID string, body func(context.Context) (Value, error)) (Value, error)
    Step(ctx context.Context, step StepSpec, call func(context.Context) (Result, error)) (Result, error)
    Begin(step StepSpec) error        // a step that must not run twice is about to act
    State(key StepKey) StepState      // what is recorded of a step
    Name() string // the tier: "none", "postgres"
}
```

- **direct** (no store) calls each function as it comes.
- **dbos** wraps them in DBOS Transact for Go, whose system database is the PostgreSQL database of `state.url`. Its driver is pure Go, so the binary stays static.

The engine’s test suite runs against both implementations, so behaviour other than resuming cannot drift apart.

### How a run maps onto DBOS

| Sidera | DBOS | Identity |
| --- | --- | --- |
| A run | Workflow | Run ID, which is also the application version: a process picks up its own run only |
| A `parallel`, `serial` or `spawn` body | Top-level workflow, not a child: DBOS numbers children in the order they start | Run ID + task ID (section 11), so goroutine scheduling never changes the numbering |
| An operation call | Step, its `Result` checkpointed | Task ID + position of the call within the task |
| Secret resolution | Not a step: resolved again on resume | Secrets cannot be printed or compared, so a new value cannot change the program’s path |

Every operation is a step, whatever its mark: replay must return the recorded result, because a fresh result could send the program down a different path. Check runs are never durable, since they change nothing.

### Resume

`sidera course resume <run_id>` continues an interrupted run:

1. **Binding.** The run’s recorded hashes (program and its locked module graph, params, fleet snapshot, plugin lockfile, `srlib`) must match the current ones; otherwise resume refuses and names what changed.
2. **Leases.** The run takes its host leases again, also of a host where it only replays what was done, so that its end gives them all back; a lease held under its own run ID counts as its own (section 10). If a host cannot be reached for that, the run warns and goes on.
3. **Replay.** The program runs from the start; completed steps return their recorded results without touching the hosts.
4. **The step in flight** at the crash runs again. An operation that acts is not re-run blindly: resume refuses, names it, and needs `--rerun-inflight` to go on.

Without a state store, `resume` refuses and points to `--state`. Automatic takeover of a crashed controller’s runs by another controller is left out: an operator resumes the run from any controller that reaches the PostgreSQL database.

### Threat model

| Threat | Mitigation |
| --- | --- |
| Step results in the database disclose data (generated keys, addresses) | Every result is sealed with `state.key` before it is stored; PostgreSQL requires TLS with `verify-full` and a role limited to the Sidera schema |
| A tampered row changes what replay returns | Sealing authenticates each result, with its run, task and position; a row that fails it stops the resume |
| A DBOS upgrade changes recovery semantics | DBOS is pinned; the behaviours the design relies on are listed and checked by a regression suite on every upgrade |

## 13. CLI, project layout and a worked example

### Project layout

```
site/
  sidera.yaml          # fleet sources, defaults (forks, timeouts), secret backends
  sidera.lock          # pinned plugins (name, version, sha256) and module hashes
  fleet.star
  main.star           # a course: PARAMS, main(), other entry points
  lib/
    web.star
    db.star
```

`sidera.yaml` is read with a YAML 1.2 parser and decoded strictly into typed structures, which removes YAML’s usual traps:

- **Unknown keys are errors**, with the file, line and the nearest known key.
- **No implicit typing.** Values are decoded into the type the setting declares: a string setting keeps `no`, `on`, `08` or `1:30` as written, and a boolean accepts only `true` and `false`.
- **No anchors, aliases or tags.** The file is small and read by people: each setting is written where it applies, and an alias or a custom tag is an error.
- **One document per file**, UTF-8, at most 1 MiB.
- **Secrets are references** (`vault:...`, `env:...`, `file:...`), never literal values; a setting typed `secret` that holds a literal is an error.

```yaml
fleet: [fleet.star, "plugin:openstack"]   # sources, merged in order
forks: 50
timeout: 4h
op_timeout: 10m
ssh:
  user: deploy                    # for hosts that name none
  identities: [~/.ssh/deploy]     # default: ~/.ssh/id_ed25519, id_ecdsa, id_rsa
  known_hosts: [known_hosts]      # default: ~/.ssh/known_hosts, /etc/ssh/ssh_known_hosts
  connect_timeout: 15s
  post_quantum: prefer            # or require (sidera-post-quantum.md)
identity:                         # who vouches for a run (sidera-identity.md)
  spiffe: unix:///run/spire/agent/public/api.sock
plugins:                          # settings each plugin declares
  openstack: {ca_file: ca.pem}
sources:                          # settings of plugins as fleet sources
  openstack: {cloud: prod, token: env:OS_TOKEN}
```

Relative paths start from the project root; a command line option overrides its setting.

`sidera config show` prints the effective configuration, with the line each value came from and secrets as references. It starts the plugins to learn their settings, but does not configure them, so it reads no secret.

### Names

The product is **sidera**, Latin for "the stars"; until 0.3 it was *sidereal*. The name holds for the binary, the Go module (`github.com/dihedron/sidera`), the project files (`sidera.yaml`, `sidera.lock`, `.sidera/`), the user's directories (`~/.config/sidera`, `~/.local/share/sidera`), the environment (`SIDERA_*`), the plugin protocol's package (`sidera.plugin.v1`) and the plugins (`sidera-<name>`, such as `sidera-lxd`). Nothing reads the old names: before 1.0, a rename keeps no compatibility. The release key keeps its first user ID, `sidereal packaging`.

sidera's words follow a star journey. They hold for the commands, the language, the files, the plugin protocol, the code and every document:

| Word | What it is | Was |
| --- | --- | --- |
| **course** | A program: an entry module and the function it names (`main` unless given after a colon) | play |
| **apply** | Running a course, which changes the hosts | run (the verb) |
| **preflight** | Checking a course without running it | lint |
| **simulate** | Running a course in check mode: it predicts changes and makes none | check |
| **fleet** | The hosts and groups: `fleet.star`, the `fleet` setting, `ctx.fleet`, fleet sources (`FleetSource` in the protocol) | inventory |
| **logbook** | The run records of a project, each one an entry | run records |

One execution of a course is still a **run**: `run_id`, the events `run.start` and `run.end`, and the log key `run_id` keep their names, which log consumers depend on. Operations keep theirs (a check mode run calls each operation's check), and so do plugins, the configuration and `.sidera/`.

### Commands

Commands follow `sidera <object> <verb>`. The object that runs a program is a **course**.

| Command | Purpose |
| --- | --- |
| `sidera course apply main.star[:entry] -p key=val --limit expr` | Apply a course |
| `sidera course simulate main.star ...` | Predict changes, make none: check mode |
| `sidera course show main.star` | The parameters of a course and what its modules need; `-o json` for programs |
| `sidera course preflight main.star` | Resolve loads, validate every operation call statically where argument values are literals, check futures are joined, check that the files named by `src` exist |
| `sidera course test lib/web_test.star` | Run Starlark tests against mocked operations (`mock.op("pkg.package", returns=...)`) |
| `sidera course resume <run_id> [--rerun-inflight] [--approve \| --refuse] [--comment TEXT]` | Continue an interrupted run from its last checkpoint; needs a state store (section 12) |
| `sidera fleet show [host]` | Print hosts, groups and merged vars with the origin of each key |
| `sidera operation list` / `show <namespace.name>` | Operation reference from plugin manifests |
| `sidera plugin install / lock / list` | Manage plugins and `sidera.lock` |
| `sidera module lock / vendor` | Pin Git modules in the lockfile; copy them into the project |
| `sidera logbook list / show <run_id> / diff <a> <b>` | Inspect the logbook |
| `sidera logbook discard <run_id>` | Remove what the state store holds of a run |
| `sidera version [-v] [-u]` | Show the version; `-u` asks GitHub whether a newer release exists |
| `sidera completion <shell>` | Print a shell completion script |
| `sidera config show` | Print the effective configuration, with the file and line of each value and secrets masked |

### Worked example: provision, configure, roll out

```python
load("@op//openstack", "openstack")
load("@op//pkg", "pkg")
load("@op//service", "service")
load("//lib/web.star", "deploy_web")

KEYSTONE = "https://keystone.example.org:5000/v3"

PARAMS = params(
    env = param.string(enum = ["staging", "prod"], default = "staging"),
    extra_web = param.int(default = 0, min = 0, max = 5),
    version = param.string(),
)

def provision(os, n):
    def one(i):
        vm = openstack.server(os, name = "web-new-%d" % i,
                              flavor = "m1.small", image = "debian-12")
        h = host(vm.out.name, address = vm.out.ipv4, user = "debian", groups = ["web"])
        wait_for(h, condition = "ssh", timeout = "5m")
        return h
    return hostset(join([spawn(one, i) for i in range(n)]))

def main(ctx):
    inv = ctx.fleet
    # an Endpoint: no network call and no secret resolved until first use
    os = openstack.connect(auth_url = KEYSTONE, project = "web-" + ctx.params.env, user = "deploy",
                           password = secret("vault:kv/openstack/" + ctx.params.env + "#password"))

    new_f = spawn(provision, os, ctx.params.extra_web)            # fork
    old = inv.select("group:web and var:env == " + repr(ctx.params.env))
    new = join([new_f])[0]                                       # join

    # New hosts take no traffic yet: configure them all at once.
    fresh = parallel(new, lambda h: deploy_web(h, ctx.params.version))

    # Existing hosts serve traffic: canary one, then 25% batches, stop on any failure.
    rolled = serial(old, lambda h: deploy_web(h, ctx.params.version),
                    batch = [1, "25%"], max_fail = 0, pause = "30s")

    return struct(
        new_hosts = [h.address for h in fresh.ok()],
        updated = len(rolled.ok()),
        changed_config = [h.name for h in rolled.ok() if rolled[h].value.config_changed],
    )
```

Every input, fan-out, batch size, failure tolerance and output is on the page; there is no hidden state between the provisioning stage and the rollout.

## 14. Decisions and open questions

Decided on Dec 18, 2026:

| Question | Decision | Section |
| --- | --- | --- |
| Name | Sidera (was Cylon, then Tachyon, which clashes with 1E’s Tachyon endpoint platform) | throughout |
| `while` behind a flag | Never; `retry()` and `wait_for()` cover polling | 3 |
| Module registry | Git, pinned to commit hashes in the lockfile; vendoring optional | 3 |
| Static typing | At boundaries only: operations, `PARAMS`, `record()` | 4 |
| Secret backends | `env` and `file` built in; Vault/OpenBao and SOPS as first-party plugins | 4 |
| Check-mode fidelity | Unknown values propagate; calls with Unknown inputs are skipped and reported | 6 |
| sudo password | Passwordless scoped sudo by default; password mode opt-in per group | 10 |
| Concurrent runs | Per-host lease on the target; `--no-lease` to opt out | 10 |
| Interrupted runs | Optional durable execution on DBOS: none by default, PostgreSQL by configuration, same code; without it, run again, with `check` to see what is left | 12 |
| Command line | Object and verb everywhere; programs run as courses (course apply, check, lint, test); v1 has no state store | 12, 13 |
| API connections | Endpoint values made by connect operations; one plugin session per endpoint, opened on first use; secrets resolved only into Connect | 4, 6, 9 |
| Configuration format | YAML (sidera.yaml), YAML 1.2, strict typed decoding, no anchors, aliases or tags | 13 |

Still open:

- [ ] **Trademark.** Confirm “Sidera” is free for a public release.
- [ ] **Workload identity.** Whether to adopt the SPIFFE design of section 15, and how the controller is authorised to request SVIDs.
- [x] **Lease takeover.** `/tmp` is sticky, so only the lease owner or root can take over an expired lease. Accepted on Dec 31, 2026: the error says what to remove.
- [x] **Long commands.** How a command on a target survives a lost connection: `detach = True` on `cmd.run` and `cmd.sh` (`sidera-detached-commands.md`, approved on Dec 31, 2026).

## 15. Workload identity (proposed)

*Status: proposal, not part of v1 until the open question in section 14 is settled.*

Each operation could run with a short-lived SPIFFE identity for the pair (program, host), so that what a scriptlet may fetch or call depends on which program is configuring which host, not on a shared automation account. Targets stay agentless: the controller obtains the identity and hands it to the scriptlet.

### Identity

`spiffe://<trust-domain>/sidera/<program-sha256>/<host>`, with selectors `sidera:program:<sha256>` (the entry module and its locked `load()` graph), `sidera:host:<name>`, `sidera:run:<run_id>` and `sidera:op:<namespace.name>`. SPIRE registration entries decide which (program, host) pairs exist, so authorisation lives in SPIRE, not in the program.

### Flow

1. The controller runs next to a SPIRE agent and obtains SVIDs on behalf of its tasks, either through SPIRE’s Delegated Identity API or a custom workload attestor that reports the selectors above.
2. Before an operation whose manifest declares `wants_identity`, the engine requests a JWT-SVID (audience set by the operation) or an X.509-SVID with a TTL no longer than the operation’s deadline.
3. The SVID reaches the scriptlet on stdin, like a secret: never in argv, the environment or on disk, and redacted in every event.
4. The scriptlet presents it to OpenBao/Vault (JWT auth), ligo or another service, which grants only what that (program, host) pair is entitled to.

### Threat model

| Threat | Mitigation | Residual risk |
| --- | --- | --- |
| Compromised controller claims any program | Program hash is attested by the controller alone; SPIRE entries limit the pairs it can request | A compromised controller can still act as any registered program: protect it like a CA |
| Controller requests an SVID for a host it is not configuring | Host selector must match a host known to SPIRE through node attestation (lxd-spiffe, openstack-spiffe) | Hosts without node attestation get weaker guarantees; refuse or flag them |
| SVID stolen on the target | Short TTL, audience-bound JWTs, stdin only, nothing written to disk | Root on the target can read process memory during the operation |
| Replay of an SVID by another program | Audience per operation, TTL within the deadline, run ID selector | Window equal to the TTL |
| Program changed after registration | Hash covers the locked module graph; a changed program gets a different ID and no entry | Registration process must review program changes |

### Open points

- Delegated Identity API or custom attestor on the controller.
- Whether the host part should come from the target’s own node attestation instead of the controller’s claim, for targets that run a SPIRE agent.
- How entries are created: by hand, by `sidera` from the fleet, or by ligo.

# sidera: modules from Git (`@git//`, `module lock`, `module vendor`)

Status: **implemented** (2026-12-23), with the decisions of §11 and the changes of §12. The last part of milestone M9 (`sidera-plan.md`). It makes real spec §3 ("Shared modules come from Git ... a run never fetches anything the lockfile does not pin") and the row of spec §13 for `sidera module lock / vendor`.

## 1. Purpose

Courses are shared as modules in Git repositories: a library of recipes (CIS hardening, a Patroni cluster, a Kafka cluster, an OpenBao cluster, Keycloak with OpenLDAP) that projects load instead of copying. The first such library is the repository `sidera-module-library` (§10), which is also the test bed of this spec.

A module from Git is code that drives the fleet, so the design is about trust. A project names the version it wants. `sidera module lock` resolves that version once, to a commit and a hash of the files. A run loads only those bytes, verified, and never reaches the network for anything the lockfile does not pin.

## 2. Labels

```python
load("@git//github.com/dihedron/sidera-module-library:patroni/cluster.star@v0.1.0", "cluster")
```

`@git//HOST/OWNER/REPO:PATH@REF`:

- `HOST/OWNER/REPO` names the repository. It is fetched from `https://HOST/OWNER/REPO.git`, unless `sidera.yaml` maps it to another URL (§6). The parser accepts lower-case host names, and owner and repository names of letters, digits, `.`, `_` and `-`. It refuses user names, passwords, ports, `..`, and any character a shell or a URL would read.
- `PATH` is a `.star` file in the repository, with the rules of `//` paths (no `..`, no leading `/`).
- `REF` is a tag (`v0.1.0`), a branch (`main`), or a full commit hash of 40 hex digits. Tags are the norm. `module lock` warns about a branch, because what it names moves.

**Inside a module from Git**, a `//` label means the same repository at the same commit: `load("//lib/pki.star", "issue")` in `patroni/cluster.star` loads `lib/pki.star` of the library, not of the project. A module of a repository can never load a file of the project that loads it. It may load `@op//` namespaces, `@std//` modules and other `@git//` modules.

## 3. `src` and other files of a module

A module from Git ships its scripts, templates and files next to its code: `cmd.sh(h, src = "patroni/bootstrap.sh")`. A path in `src` is relative to the root of the repository of **the module that makes the call**, just as a `//` label is.

The engine does the mapping, because plugins see only paths of the project:

- A manifest marks the input fields that name a file of the project with `project_file: true`, a new flag of `Field` in protocol v1 next to `known_after_apply`. `std` marks `src` of `cmd.*`, `file.*` and `local.*`. Third-party plugins mark theirs.
- When the call site of an operation is in a module from Git, the engine rewrites each `project_file` argument from `PATH` to the module's place in the project: `.sidera/modules/HOST/OWNER/REPO@COMMIT/PATH` (§4), or the vendored copy. The plugin still confines the path to the project as it does today, so a module cannot reach outside its own tree. `..` in such a path is refused before the rewrite.
- `course preflight` checks these files in the module's tree.

So a path the project passes to a module is read in the module's tree, not the project's. A module that needs a file of the project, such as a certificate, takes its **contents** (text, or a secret for a key), and the project reads the file itself with `local.read` or `secret("file:...")`. The library's modules follow this rule (§10), and their documentation says so.

## 4. The lockfile and the cache

`sidera.lock` gains `modules`:

```json
{
  "version": 1,
  "plugins": [...],
  "modules": [
    {
      "repo": "github.com/dihedron/sidera-module-library",
      "ref": "v0.1.0",
      "commit": "4f1c2e...40 hex",
      "sha256": "9b0d...64 hex"
    }
  ]
}
```

- **`sha256`** is the hash of the module's tree, so the same files always give the same hash. It covers the sorted list of regular files, each with its path, its size and its SHA-256 (not its mode: §12). It does not hash Git's own objects, so a vendored copy can be checked without Git. Symbolic links, submodules and files larger than `MaxModuleSize` are refused.
- **The cache:** `.sidera/modules/HOST/OWNER/REPO@COMMIT/` in the project, holding the files of the commit, read-only (mode 0444 and 0555). `.sidera/` is not versioned already, as the logbook lives there.
- **A run:** each `@git//` load looks up its `(repo, ref)` in the lock. If the pair is missing, the run refuses: `@git//github.com/x/y@v1: not in sidera.lock: run sidera module lock`. Otherwise the run uses the cache or the vendored copy, and checks its hash against the lock before anything loads. A missing cache is fetched by the pinned commit (§5), which the spec's rule allows ("anything the lockfile does not pin"), and checked the same way. A hash that does not match stops the run before the course starts: `github.com/x/y@4f1c2e: the files do not match sidera.lock (changed since the lock?)`.
- **Vendoring:** `vendor/modules/HOST/OWNER/REPO@COMMIT/` is a copy that a project versions for offline and air-gapped runs. It is used when present, with the same hash check, and the cache is not consulted.

## 5. Fetching

The engine runs the controller's `git` binary. It needs no Go Git library, and it uses the operator's own credentials (SSH agent, credential helpers) for private repositories, so sidera never holds a token. The `git` binary is needed only by `module lock` and by a run whose cache misses. A vendored project needs no `git`.

Each fetch:

- runs `git` with arguments, never through a shell, with a context deadline (`--timeout`, default 2m);
- sets the environment `GIT_TERMINAL_PROMPT=0`, `GIT_ASKPASS=` and `GIT_CONFIG_NOSYSTEM=1`;
- passes `-c protocol.allow=never -c protocol.https.allow=always -c protocol.ssh.allow=always`, `-c core.hooksPath=/dev/null`, `-c submodule.recurse=false`, and `-c core.autocrlf=false -c core.eol=lf` so that the archive holds the bytes of the commit on every controller;
- runs `git init --bare` in a temporary directory, then `git fetch --depth 1 --no-tags URL COMMIT` (`module lock` resolves a tag or a branch to its commit with `git ls-remote` first), then `git archive COMMIT`, read by sidera's own tar reader into the cache directory with the checks of §4 (no links, no absolute paths, no `..`, size caps);
- removes the temporary directory.

No checkout is made, so Git runs no filter, hook or attribute of the repository on the controller.

## 6. Commands and settings

| Command | What it does |
| --- | --- |
| `sidera module lock` | Scans the project's modules for `@git//` labels, and the fetched modules for theirs (transitively). It pins each `(repo, ref)` that is not in the lock yet: resolve, fetch, hash, write. Pins already there are kept as they are |
| `sidera module lock --update [REPO...]` | Resolves the refs of the named repositories again, or of all of them, and replaces their pins. The run prints each change as `repo ref: old -> new` |
| `sidera module lock --prune` | Removes the pins no label uses any more |
| `sidera module vendor [--prune]` | Copies every pinned module into `vendor/modules/`, checked against its hash, and writes `vendor/modules/.gitattributes` (`* -text`) so that Git keeps their line ends. `--prune` removes the vendored copies the lock no longer pins |
| `sidera module list` | Each pinned module: repository, ref, commit, and whether its cache or vendored copy is present and matches |

Following the project's rule on explicit destructive flags, re-pinning (`--update`), removing pins (`--prune`) and removing vendored copies (`vendor --prune`) are opt-in flags, and a plain `module lock` changes no pin that exists. The course commands (`apply`, `simulate`, `preflight`, `test`) take `--offline`. `course test` skips `vendor/modules/`, whose tests are the module's own.

The `modules` section of `sidera.yaml`:

```yaml
modules:
  urls:                       # HOST/OWNER/REPO -> URL, e.g. a private mirror or SSH
    github.com/acme/private: git@github.com:acme/private.git
  timeout: 2m
```

A URL in `urls` must use `https://` or the SSH form, and must not contain a password. The lockfile never holds a URL, only the repository's name, so a mirror changes nothing in it.

## 7. Plugins of a module

A module from Git that loads `@op//ns` needs the project to have that plugin. `module lock` reports a namespace that no plugin of `sidera.lock` provides: `github.com/x/y:patroni/cluster.star needs @op//lxd: sidera plugin install lxd@VERSION`. Modules do not pin plugins: the project chooses its plugin versions.

## 8. Threat model

- **A module is code with the power of the run.** It drives operations on the fleet, as root where it asks for `_become`, and it reads the secrets the course gives it. Pinning is what makes a review mean something: the lock names a commit and a hash, a change of either is a change of the lockfile, and that change shows up in the project's review. `--update` is never implicit.
- **A tag moved upstream** changes nothing for a locked project: the commit and the hash are pinned. `module lock --update` shows the change.
- **A compromised cache, mirror or vendored copy** fails the hash check before the course loads. A mirror's URL lives in `sidera.yaml`, not in the lock, so it cannot change what the lock accepts.
- **Fetching** runs the controller's `git` with protocols restricted to https and ssh, hooks off, no submodules and no checkout, so no code of the repository runs on the controller. The archive is unpacked by sidera with links, absolute paths, `..` and oversized files refused. The fetch has a deadline.
- **Credentials** stay with Git and the SSH agent. Labels cannot carry them, `sidera.yaml` URLs refuse passwords, and nothing is logged beyond the repository's name.
- **Confinement:** a module's `//` loads and its `src` files stay in its own tree at its own commit. It cannot load or read the project's files, other than through arguments the project passes it.
- **Untrusted input** gets a fuzz target, as rule 9 asks: the label parser (`FuzzGitLabel`), the lockfile's `modules` (in the existing lockfile fuzz target, if there is one, or a new one), and the tree hash over an unpacked archive.

## 9. Acceptance

1. A project that loads `@git//github.com/dihedron/sidera-module-library:...@v0.1.0` and runs `sidera module lock` gets a pin. `course preflight` and `course test` then pass with the network off, and `course apply` of one of its courses passes on the lab.
2. Changing one byte in the cache fails the next run with the hash error. With `module vendor` and the network off, the run passes.
3. A label not in the lock is refused. `module lock --update` shows `ref: old -> new`.
4. A test repository with a symbolic link, a submodule, a `..` path and a file of a forbidden size is refused by `module lock`. A local test repository served over a `file://` URL is refused by the protocol rule. The tests use a local bare repository through a test-only setting, so no test reaches the network.
5. `src` in a module from Git reads the module's file, not the project's, and `..` out of it is refused.
6. Coverage of the new code is 80% or more, and the fuzz targets run in `make fuzz`.

## 10. The library: `sidera-module-library`

A repository of its own, `github.com/dihedron/sidera-module-library`, MIT, versioned by tags. It holds recipes taken from the labs and the showcases, each a module with documented parameters, its scripts next to it, and `_test.star` tests run by its CI with `course test`:

| Directory | Recipe | From |
| --- | --- | --- |
| `cis/ubuntu-24.04`, `cis/rocky-9` | CIS hardening | sidera's former showcases |
| `patroni/` | a Patroni cluster with etcd (PostgreSQL) | veho's lab (`courses/db.star`) |
| `iam/` | Keycloak and OpenLDAP | veho's add-ons (`courses/keycloak.star`, `courses/ldap.star`) and ligo's `identity.star` (OpenLDAP) |
| `openbao/` | an OpenBao (or Vault) cluster on integrated storage (Raft), and its management: init, unseal, policies, auth methods | ligo's `identity.star` has single servers over TLS; the cluster and its management are new |
| `kafka/` | a Kafka cluster in KRaft mode, with TLS | new: no lab has Kafka |

The library's CI runs `course preflight` and `course test` on every module. A lab of the library (LXD) applies each recipe for real, as an overnight run (rule 14). The showcases were removed from sidera on 2026-12-26: the library has them.

## 10.1 Out of scope

- Signatures of tags or commits (`git verify-tag`): the hash in the lock is the anchor. This is backlog.
- A registry or an index of libraries.
- Modules from archives over plain HTTPS (only Git).

## 11. Questions

1. Should the cache live in the project (`.sidera/modules`, as proposed, so that `src` mapping stays inside the project root that plugins confine to) or in the user's cache (`~/.cache/sidera`, shared across projects)? Decided: in the project. Plugins already confine files to the project, and a cache shared across projects is a second place to trust.
2. Should `course apply` fetch a pinned module whose cache is missing (as proposed), or refuse and ask for `module lock` or `module vendor`? Decided: fetch, since the lock pins it and the hash checks it. `--offline` refuses instead.
3. Should a branch be allowed as `REF` at all? Decided: yes, with the warning, because the lock pins its commit anyway.

## 12. Changes made in the implementation

1. **The hash leaves out the mode.** Windows keeps no executable bit, so a hash with the mode would never verify a Linux lock there. sidera runs no file of a module on the controller, so the bit carries no trust. The cache still writes files read-only (0444, 0555 if executable), except on Windows.
2. **Line ends are pinned.** `git archive` runs with `core.autocrlf=false` and `core.eol=lf`, and `module vendor` writes `vendor/modules/.gitattributes`, so the bytes the hash covers are those of the commit on every controller and in every checkout.
3. **`module vendor --prune`** removes stale vendored copies: deleting needs an opt-in flag, like `module lock --prune`.
4. **The label grammar lives in `lang`** (`ParseGit`, `CheckRepo`, `CheckRef`, `CheckGitURL`), because `plugin` and `config` import `lang` and both need it; `internal/module` holds the fetcher, the tree, the store and the lock logic.
5. **A module that calls `local.write`** writes into the project that loads it, as the project's own modules do. A known limit, listed in the README.

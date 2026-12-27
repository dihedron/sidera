# Sidera — backlog

Work agreed for after v1. Each item names the spec section that describes it.

| # | Item | Spec | Notes |
| --- | --- | --- | --- |
| B-1 | Durable execution on PostgreSQL: the lab and chaos runs that are left (`sidera-durability.md` §9, step 3) | §12 | Same interface as v1. Request masked parameters again and resolve references afresh (§12). SQLite was dropped on 2026-12-27: whoever wants to resume runs has a PostgreSQL. It took in B-2. Design: `sidera-durability.md`; the commands are done |
| B-3 | Workload identity with SPIFFE/SPIRE | §15 | Proposal; decide the open question in §14 first |
| B-4 | Windows targets over WinRM | §1 (non-goals) | Transport abstraction leaves room for it |
| B-5 | Trademark check of the name "Sidera" | §14 | Before any public release |
| B-6 | Lease takeover through `become` | §10, §14 | Only if a sticky `/tmp` proves a problem |
| B-8 | Distribution of plugins: `plugin install` from a URL or a registry, with signatures | §9 | Today it takes a local file |
| B-13 | Commands that survive a lost connection (`cmd.run(detach=True)`) | §6, §14 | Ansible's `async`; a status file that is polled, bounded by `_timeout` |
| B-15 | Changing a user where there is no `usermod` (BusyBox), versions with pacman | §6 | Today a preflight refuses, names the package to install and changes nothing |
| B-23 | A module of the library: a k3s cluster, after `k3s-ansible` | §3, §6 | Next, after the CIS course for Rocky Linux 9. One node gives a token to the others: secrets between hosts, order between groups |
| B-24 | A module of the library: PostgreSQL, after the role `geerlingguy.postgresql` | §3, §6 | Next, after B-23. Databases, users and settings that differ by distribution; it shows what a `postgresql` plugin would need |
| B-26 | Short-lived SSH certificates from Vault or OpenBao, for a key made in memory for each run; the controller logs in to them with a SPIFFE SVID where SPIRE is there, else with a token or AppRole | §4, §10, §15 | Configured in `sidera.yaml`, by host or group; key files and the agent stay. `sshd` does not accept an SVID itself, so it buys the certificate. A certificate has to outlive reconnections and restarts of the host, or be renewed. The signed mode only: one-time passwords need a helper on the target. Needs a threat model; related to B-3 and B-7 |
| B-27 | Black-box comparison of the core operations with Ansible's: the same cases through both on the machines of the lab, then compare the state of the host, what counts as a change, and the second run | §6 | Finds the edge cases the scriptlets miss. Cases come from documentation, POSIX and fuzzing. The modules and tests of `ansible-core` are GPLv3 or later: nobody who writes our code reads or translates them, so that sidera's copyright stays with its author, who can license it in other ways too. Ansible runs from `test/`, and is never shipped |
| B-31 | Modules from an artifact repository (Nexus Repository OSS or Pro, a raw or Maven repository), next to Git: a second `module.Fetcher`, with labels and lock pins of its own (a version and a digest instead of a ref and a commit) | sidera-git-modules.md §4, §5, §10.1 | `internal/module` already reaches sources through the `Fetcher` interface; `Git` is its one implementation. The tree hash, the cache, vendoring and the checks before a load stay as they are. Credentials stay out of sidera, as for Git: a netrc or a credential helper |
| B-36 | Skills for agents that write courses, modules and plugins: a Claude Code plugin in this repository | §3, §6, §9 | Requested on 2026-12-25. A course skill: the dialect (no `while`, no recursion, no implicit facts; data through `ctx`, arguments and return values), `spawn`, `join`, `_become`, Unknown and `is_known`, and the loop: the arguments from `sidera operation list` and `operation show`, never guessed, then `course preflight`, `course test` with mocks, `course simulate`, and `apply` last. A module skill: the conventions of sidera-module-library (`@git` labels, `sidera.lock`, a manual and tests for each module). A plugin skill: the SDK, `sdktest`, releasing and signing. The skills point at the manual and at `operation show` rather than copying schemas; any list they hold is checked by a test, as the manuals are. Needs a spec |
| B-37 | An MCP server, `sidera mcp` over stdio, for agents | §11, §13 | Requested on 2026-12-25. Tools that only read or check: `operation list` and `show`, `fleet show`, `course preflight`, `course test`, `course simulate`, `logbook show` and `diff`, with the schemas and results as data. `course apply` only with an explicit opt-in flag, off by default. Threat model first: what hosts print reaches the agent and may carry instructions (prompt injection); `simulate` logs in over SSH with the operator's credentials and runs Check scriptlets; secrets stay redacted, as in events. The CLI's JSON output already serves agents with a shell, so it comes after B-36. Adds a dependency, the official Go MCP SDK. Needs a spec |
| B-38 | Plugins as packages of the operating system: `.deb`, `.rpm`, `.apk` and those of other package managers, as sidera's own releases have, which depend on the `sidera` package (or bring it) and install the binary into a system directory of plugins | §9 | Requested on 2026-12-25. sidera finds the plugins installed there, lists them (`plugin list`), and pins the one a project uses in `sidera.lock`, by version and hash as `plugin install` does today; a plugin found but not pinned never starts. The packages are signed with the plugin's packaging key, as sidera's are, and the hash in `sidera.lock` still decides what runs. Settles how plugin releases are signed and verified. Needs a spec, with a threat model: who may write the system directory, and an upgrade by the package manager that changes the hash under a project |
| B-43 | A cancelled call leaves no temporary file: the scripts that write a file (`file.*`, `Put`) make `.sr.XXXXXXXXXX` next to it, and the signal that ends a cancelled script can come before the rename | §10 | Found by reading the scripts, on 2026-12-27, after the same fault in the lease. Ignoring the signal is no answer there: the content may be cut short |

## Done

| # | Item | Released in | Design |
| --- | --- | --- | --- |
| B-7 | Secret sources in the plugin protocol, and the plugins `vault` and `sops` | 0.10.0; the plugins 0.1.0 | `sidera-secret-sources.md` |
| B-10 | FreeBSD, OpenBSD and NetBSD targets | 0.11.0 | `sidera-bsd.md` |
| B-20 | A secret as part of a text, in `template.render` | the result is a secret | §4 |
| B-32, B-33, B-34 | Regular expressions, tables and styles, `yaml.encode` | 0.9.0 | `sidera-course-text.md` |
| B-35 | The tools a module needs on its hosts | 0.8.0 | `sidera-module-tools.md` |
| B-40 | Declared versions | 0.12.0 | `sidera-versions.md` |
| B-41 | The library's modules made of modules, and the clusters of OpenLDAP and Keycloak | the library's 0.7.0 and 0.9.0 | `sidera-module-composition.md` |
| B-19, B-28, B-29 | `validate` for files, scripts with CRLF line endings, homes of removed users on BusyBox | 0.14.0 | `sidera-safe-changes.md` |
| B-9, B-14, B-16, B-18, B-21, B-25 | Conveniences: `h.as_user`, `masked`, lists of packages, mount options, template files and functions, `@std` modules, `recurse`, ways into hosts from fleet plugins | 0.14.0 | `sidera-conveniences.md` |
| B-39 | The library's modules on several operating systems, mixed in one cluster, and on the BSDs | the library's 0.6.0 to 0.10.0 | `sidera-module-platforms.md`, `sidera-bsd.md` §6 |
| B-42 | A module of the library: virtual machines on LXD from a YAML file | the library's 0.11.0 | `sidera-lxd-nodes.md` |

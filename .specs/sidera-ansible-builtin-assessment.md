# Ansible builtin assessment

Oct 26, 2026

## Verdict

Of the 70 modules in `ansible.builtin` ([ansible-core 2.21.5](https://docs.ansible.com/projects/ansible/latest/collections/ansible/builtin/index.html)), Sidera's core should cover 33 as operations, which collapse into 9 namespaces; 20 are not operations at all and become language builtins or plain Starlark; 14 belong in separately released first-party plugins; 3 should be dropped. Ansible's builtin collection mixes three things Sidera keeps apart: engine control flow dressed up as modules, portable host primitives, and tool- or distro-specific integrations.

### The rule for what goes in core

An operation ships in the core binary only if all three hold:

1. **Portable.** It works on any POSIX target through `srlib`, with no tool beyond the required tier in spec section 10 (feature-detected extras allowed, never required).
2. **Foundational.** A typical base server build, bootstrap or health check needs it, regardless of what the host will run.
3. **Stable abstraction.** Its interface does not depend on one distribution, package format or vendor tool; backend differences hide behind feature tests.

Anything failing (1) or (3) is a first-party plugin with its own release cycle. Anything that only manipulates the controller's state (variables, includes, inventory, output) is a language builtin, because in Sidera those are code, not tasks.

### Three departures from Ansible worth calling out

- **Templates render on the controller.** `template`, `assemble` and the Jinja lookups disappear: `file.content(h, path=, data=template.render(...))` makes the rendered text an ordinary value you can inspect, diff and test.
- **Line and block editing is read-modify-write on the controller.** `lineinfile`, `blockinfile` and `replace` become core operations that read the file, apply a pure Starlark edit from `@std//text.star`, and write back with a checksum precondition (`if_sha256=`). No `sed`/`awk` dialect issues on the target, and a concurrent change makes the operation fail instead of silently merging.
- **Downloads default to the controller.** `get_url` becomes `file.download(..., via="controller")`: the controller fetches and verifies the checksum, then pushes. Targets need no `curl` and no internet egress, which suits segregated networks; `via="target"` remains for large artifacts close to the host.

## Module-by-module assessment

### Core operations (33 modules)

| Ansible module | Sidera equivalent | Notes |
| --- | --- | --- |
| `command` | `cmd.run(h, argv=)` | argv list, no shell parsing; `idempotent: false` |
| `shell` | `cmd.sh(h, script=)` | Runs under `sh`; `interpreter="bash"` when needed |
| `raw` | `cmd.raw(h, line=)` | Skips srlib entirely; for hosts whose `/bin/sh` is broken or missing |
| `script` | `cmd.sh(h, src=)` | Local file streamed on stdin, never copied to disk |
| `copy` | `file.copy(h, src=, dest=)` / `file.content(h, path=, data=)` | Checksum compare before transfer; `file.tree` for a directory |
| `file` | `file.directory`, `file.link`, `file.absent`, `file.attrs` | One op per state instead of a `state=` switch |
| `fetch` | `file.fetch(h, path=, dest=)` | Writes on the controller under the run directory by default |
| `slurp` | `file.read(h, path=)` | Returns bytes in `out`; size-capped |
| `stat` | `file.stat(h, path=)` | GNU/BSD `stat` or `ls -ln` fallback |
| `find` | `file.find(h, root=, glob=, age=, size=)` | POSIX `find` subset only |
| `lineinfile` | `file.line(h, path=, line=, match=)` | Read-modify-write via `@std//text.star` |
| `blockinfile` | `file.block(h, path=, block=, marker=)` | Same mechanism |
| `replace` | `file.replace(h, path=, regex=, repl=)` | Go RE2 on the controller, not target `sed` |
| `tempfile` | `file.tempdir(h)` | Returns path; removed at run end unless `keep=True` |
| `get_url` | `file.download(h, url=, dest=, sha256=, via=)` | Controller-side fetch by default |
| `unarchive` | `file.unpack(h, src= or host_src=, dest=)` | `tar` required; `unzip`, `xz`, `zstd` detected |
| `user` | `user.user(h, name=, ...)` | `useradd`/`adduser` (busybox) detected |
| `group` | `user.group(h, name=)` | Same |
| `package` | `pkg.package(h, name=, state=, version=)` | Generic only; distro specifics move to plugins |
| `service` | `service.service(h, name=, state=, enabled=)` | Backend detected |
| `systemd_service` | `service.service(..., daemon_reload=)` | systemd-only options validated against detected backend |
| `sysvinit` | `service.service` | Backend `sysv` |
| `setup` | `facts.gather(h, subsets=)` | Explicit call, explicit subsets |
| `gather_facts` | `facts.gather` | Same; never implicit |
| `package_facts` | `facts.gather(subsets=["packages"])` | Folded into one op |
| `service_facts` | `facts.gather(subsets=["services"])` | Folded |
| `mount_facts` | `facts.gather(subsets=["mounts"])` | Folded |
| `getent` | `facts.getent(h, db=, key=)` | Read-only |
| `ping` | `conn.ping(h)` | Proves SSH, `sh` and become work; no Python check |
| `reboot` | `system.reboot(h, timeout=)` | Engine-assisted: drops and re-establishes the connection |
| `hostname` | `system.hostname(h, name=)` | `hostnamectl` or `/etc/hostname` fallback |
| `wait_for` | `wait_for(h, condition="port" \| "path" \| "regex")` | Bounded builtin backed by a probe scriptlet |
| `uri` | `http.request(url=, method=, ...)` | `local` op on the controller; `ca=` trusts a private CA (a file of the project), `user=` and `password=` (a secret) authenticate, `secret_body=` sends a secret; target-side requests use `cmd` |

### Language builtins or plain Starlark (20 modules)

| Ansible module | Sidera equivalent | Why it is not an operation |
| --- | --- | --- |
| `add_host` | `host(...)` constructor | Hosts are values (spec section 5) |
| `group_by` | `HostSet.filter()` / a dict of `HostSet`s | Grouping is a computation |
| `set_fact` | Assignment and return values | No mutable host namespace |
| `set_stats` | `main` return value | Run output is typed data (section 11) |
| `include_vars` | `load()` or `yaml.decode(file)` | Data loading is explicit |
| `import_tasks` / `include_tasks` | Function call | Reuse is a function |
| `import_role` / `include_role` | `load()` + function call | Roles are modules |
| `import_playbook` | Call another entry function | Composition is code |
| `validate_argument_spec` | `PARAMS` and `record()` schemas | Validated before `main` |
| `assert` | `assert_(cond, msg)` | Language construct |
| `fail` | `fail(msg)` | Language construct |
| `debug` | `log.info(...)` | Becomes an event |
| `meta` | `fail`, early `return`, `serial()` | Its actions (end play, flush handlers, clear host errors) are control flow |
| `pause` | `serial(..., pause=)`; interactive pause dropped | Unattended runs; prompts break determinism |
| `async_status` | `spawn` / `join` | Concurrency is on the controller |
| `wait_for_connection` | `wait_for(h, condition="ssh" \| "login")`: `login` makes a new connection beside the open one | Engine knows the connection state |
| `template` | `template.render()` + `file.content` | Rendering is a pure function |
| `assemble` | `"".join(...)` + `file.content` | String concatenation |

### First-party plugins, released separately (14 modules)

Changed on 2026-12-29 (`sidera-ansible-gaps.md` §2): `debian`, `redhat`, `firewall` and `sched`, now `jobs`, are modules of the library and not plugins. Whether `python`, `vcs` and `ssh` are too is open (B-70).

| Ansible module | Proposed plugin | Why not core |
| --- | --- | --- |
| `apt` | `debian` | apt-specific options (cache, autoremove, holds) |
| `deb822_repository` | `debian` | Debian repository format |
| `debconf` | `debian` | Debian only |
| `dpkg_selections` | `debian` | Debian only |
| `dnf` | `redhat` | dnf-specific options (modules, groups) |
| `dnf5` | `redhat` | Same |
| `yum_repository` | `redhat` | `.repo` format |
| `rpm_key` | `redhat` | RPM keyring |
| `pip` | `python` | Needs Python on the target |
| `git` | `vcs` | Needs `git` on the target |
| `subversion` | `vcs` | Needs `svn` |
| `iptables` | `firewall` (iptables and nftables backends) | Superseded by nftables on current distros |
| `cron` | `sched` (cron and systemd timers) | Two competing mechanisms; better as one abstraction |
| `known_hosts` | `ssh` | Narrow; `file.line` covers simple cases |

### Drop (3 modules)

| Ansible module | Reason |
| --- | --- |
| `apt_key` | Deprecated upstream; signed-by keyrings in `debian` plugin replace it |
| `apt_repository` | Deprecated upstream in favour of deb822 |
| `expect` | Answering interactive prompts is fragile and needs Python `pexpect`; `cmd.run(stdin=)` covers the legitimate cases |

## Resulting core and changes to the spec

### Proposed core namespaces

| Namespace | Operations | Target needs beyond the required tier |
| --- | --- | --- |
| `cmd` | `run`, `sh`, `raw`, `script` | none |
| `file` | `content`, `copy`, `tree`, `directory`, `link`, `absent`, `attrs`, `stat`, `read`, `fetch`, `find`, `line`, `block`, `replace`, `tempdir`, `download`, `unpack` | `tar` for `unpack`; checksum tool or shim |
| `user` | `user`, `group`, `authorized_keys` | `useradd` or busybox `adduser`; `setpriv` or `su` for the keys of others |
| `pkg` | `package` | one detected package manager |
| `service` | `service` | one detected init system |
| `facts` | `gather`, `getent` | none |
| `conn` | `ping` | none |
| `system` | `reboot`, `hostname`, `sysctl`, `mount` | none; `findmnt`, if it is there, judges a line of `fstab` |
| `disk` | `list`, `partitions`, `volume_group`, `volume`, `filesystem` | `blkid`, `wipefs`, `lsblk` and `flock` of util-linux; `sfdisk`, `lvm`, `mkfs.ext4`, `resize2fs`, `mkfs.xfs`, `xfs_growfs`, `mkswap` for what needs them |
| `http` | `request` (controller-side) | none |

The `wait_for` builtin (spec section 3) gains the `port`, `path` and `regex` conditions.

### Changes to apply in the spec

Applied with plan M8; detached commands are backlog B-13.

- **Section 6, built-in namespaces:** replace the table with the one above. Remove `pkg.repository` (moves to `debian` / `redhat`), add `conn`, `system` and `http`, and split `file` per the list.
- **Section 6, file editing:** add the read-modify-write contract: `file.line`, `file.block` and `file.replace` read, transform on the controller, and write with `if_sha256=`; a mismatch fails with `kind = "concurrent_modification"`. Expose the same `if_sha256=` precondition on `file.content`.
- **Section 6, downloads:** `file.download(via="controller" | "target")`, default `controller`, `sha256=` required unless `insecure=True` is passed explicitly.
- **Section 9, plugins:** list the first-party plugin set (`debian`, `redhat`, `python`, `vcs`, `firewall`, `sched`, `ssh`) as released independently of the engine, each with its own conformance tests.
- **Section 13, open questions:** add one item: long-running target commands that must survive an SSH drop (Ansible's `async`). Candidate: `cmd.run(..., detach=True)` using `nohup` plus a polled status file, bounded by `_timeout`.

### Deliberately left out of core

Ansible's 100+ builtin filters, \~70 tests and \~25 lookups are not operations. Starlark covers most of them natively; the rest belong in `@std` modules (`@std//text.star`, `@std//net.star`, `@std//path.star`, `@std//version.star`), with lookups that touch the controller (`env`, `pipe`, `file`, `url`, `password`) removed in favour of `PARAMS`, `secret()` and explicit operations, to keep programs deterministic.

# Comparison with Ansible

Status: **approved**, 2026-12-31. Backlog B-27.

## 1. Why

The operations of the core cover 33 modules of `ansible.builtin` (`sidera-ansible-builtin-assessment.md`). Their tests say that they do what we thought of. They do not find the case that nobody thought of: a file without a newline at its end, a link where a file was expected, a mode with a setuid bit, a user whose group exists already.

Ansible has met those cases for more than ten years. Running the same case through both and comparing the hosts finds the places where they disagree. Each of these is a fault of sidera, a fault of Ansible, or a choice that sidera made. The first are fixed; the last are written down, and people who come from Ansible can read them.

It changes `test/` and the documentation, and `internal/std` where it finds a fault.

## 2. A case

The cases are in `test/compare/cases/`, a file of YAML for each group. A case has:

| Field | Content |
| --- | --- |
| `before` | A script that makes the host ready, the same for both |
| `sidera` | One call of an operation |
| `ansible` | One task |
| `value` | What to compare of the results, if it matters: an expression for each |

`test/compare/differs.yaml` has the differences that are meant: the reason, in words for people who come from Ansible, with the cases that show it and what differs in them. Many cases share a reason. One that is `open` waits for a decision, and is not in the manual.

For each case and each system, two containers are made from the same image, and `before` runs in both. Then sidera, as a library, acts on one and Ansible on the other, over SSH, with the same login user and `sudo`, as `ansible-core` knows no `doas`. The image of both has Python, which only Ansible needs. The containers of a system share one network, each with a port of its own.

## 3. What is compared

1. **The state of the host.** A script of ours lists it before and after:
   - files under the directory of the case: kind, mode, owner, group, size, checksum, target of a link;
   - accounts, groups and their members;
   - packages;
   - services: running, and enabled at boot.
   Times and process numbers are left out.
2. **What counts as a change**, in the first run.
3. **The second run**: whether it changes anything, by its own word and by the state.
4. **The simulation** against Ansible's check mode: what is predicted, and that the host stays as it was.
5. **Success or failure.** The texts of errors are not compared.

A case passes when both agree, or when they differ exactly as `differs.yaml` says. A difference that is written down and no longer appears fails too, so that the list stays true.

## 4. Which cases

| Group | Ansible | sidera |
| --- | --- | --- |
| Files | `copy`, `file`, `lineinfile`, `blockinfile`, `replace`, `unarchive`, `stat`, `find`, `slurp`, `get_url` | `file.*` |
| Accounts | `user`, `group`, `getent` | `user.*`, `facts.getent` |
| Packages | `package`, `package_facts` | `pkg.package`, `facts.gather` |
| Services | `service`, `systemd_service`, `service_facts` | `service.*`, `facts.gather` |
| System | `hostname`, `cron`, `known_hosts` where sidera has them | `system.*` and the others |
| Commands | `command`, `shell` with `creates` | `cmd.*` |

Some 120 cases to begin with: for each argument that both have, its usual value, its edge, and a host that is already half way.

**At random.** For `file.line`, `file.block`, `file.replace` and `file.attrs`, a generator makes small files and arguments from a seed: empty lines, no newline at the end, CRLF, bytes that are not UTF-8, markers that are there twice. One minute for each. A case that differs is printed with its seed, and is added as a case once it is understood. Regular expressions are taken from what RE2 and Python have in common, as the rest differs by design.

**Systems:** Debian, Ubuntu, AlmaLinux 9 and 10, and Alpine: the containers of `make lab`. Services need the images with an init system, which are there. Packages are not compared on Alpine: `ansible-core` has no module for `apk`. What needs a machine of its own, `mount` and `reboot`, is left out.

## 5. Licences

`ansible-core` is under the GPL, version 3 or later. sidera is AGPL-3.0-only and may be licensed in other ways too, so its author must keep all the rights in it.

- Nobody who writes sidera's code reads the source of Ansible's modules or of its tests, for this work or any other, people and programs alike. That includes the examples in its documentation: cases are made from what the documentation says that an argument does, in our words and with our values.
- When both differ, the decision rests on the documentation, on POSIX and on what the host shows, not on how Ansible does it.
- Ansible is a program that the test starts, in a container of its own. Nothing of it is in the repository, in `go.mod`, in a release or in an image that we publish.
- The output of a failing play is cut to its message: a traceback would show source.

## 6. Threat model

| Threat | Mitigation | What remains |
| --- | --- | --- |
| A package from PyPI is not what it should be | The version and the checksums of `ansible-core` and all it needs are pinned (`pip --require-hashes`) | A fault in the pinned version |
| A case harms the machine of a developer | Both programs run in containers, and the targets are containers. No case names the controller | Docker itself, as in `make lab` |
| Secrets in the results | Keys and passwords are made for each run, and nothing of the machine is mounted | |

## 7. How it runs

- `make compare`, with Docker, as `make lab`; `make compare CASE=file-line` for some of them. Systems run side by side, and Ansible keeps one connection for each. The aim is ten minutes for all.
- Not in the CI of each pull request, as it needs minutes and the network. It runs after a change in `internal/std/sh`, as `make lab` does for `internal/remote`; `AGENTS.md` says so.
- The harness has tests of its own: planted differences of each kind of section 3 must be found.

## 8. What comes out

1. Fixes in `internal/std`, each with a test there, in pull requests of their own. One that changes what an operation promises is asked first.
2. A chapter in the user part of the manual, "Coming from Ansible": the operation for each module, and the differences that are meant, made from `differs.yaml`, so that it cannot go stale.

## 9. Left out

- Speed. It would be a benchmark, with rules of its own.
- Modules outside `ansible.builtin`, though `sidera-ansible-gaps.md` covers some of them (`mount`, `sysctl`, LVM, SELinux).
- The BSDs, and the sidera library's modules.

## 10. Approved on 2026-12-31

1. The comparison as in sections 2 to 4: five systems, some 120 cases, and the four generators.
2. The rule about Ansible's source and examples (section 5).
3. `make compare` by hand after changes in `internal/std/sh`, not in CI (section 7).
4. The chapter "Coming from Ansible" (section 8).

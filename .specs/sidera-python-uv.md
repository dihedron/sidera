# Python with uv

Status: draft of 2026-12-30, for approval; the questions are in section 9. Backlog B-74. The module `python-pip` of the library stays as it is ([sidera-ansible-rest.md](sidera-ansible-rest.md), section 3).

## 1. Purpose

A second module of the library, `python-uv`, beside `python-pip`. It installs [uv](https://docs.astral.sh/uv/) where it is missing, and does everything through it:

| Task | `python-pip` | `python-uv` |
| --- | --- | --- |
| An environment from a file of requirements or a list | yes | yes |
| A project with `pyproject.toml` and `uv.lock` | through `uv export` | yes |
| Another version of Python than that of the host | no | yes |
| A program of Python for all accounts, such as `httpie` | in an environment | yes |
| What the host needs | `python3`, `python3-venv` | nothing: uv is one static program |

It takes no change of sidera, and no plugin.

## 2. The functions

```python
load("@library//python-uv/uv.star", "environment", "project", "tool", "uv")

# the code and its uv.lock are there already, for example from git.checkout
project(h, path = "/srv/shop", user = "shop", python = "3.13")
```

| Function | What it does |
| --- | --- |
| `uv(h, version = "", sha256 = {})` | uv is on the host. The others call it, so a course seldom has to |
| `project(h, path, user, src = "", python = "", groups = [], extras = [], build = False)` | The environment `path/.venv` is what `path/uv.lock` says. With `src`, a directory of the sidera project, it puts `pyproject.toml` and `uv.lock` there first |
| `environment(h, path, user, requirements = "", packages = [], ...)` | As in `python-pip`, with the same arguments, and `python` |
| `tool(h, name, version, python = "")`, `no_tool(h, name)` | A program of Python in an environment of its own, in `/usr/local/bin` for all accounts |

`project` and `environment` also take `index`, `index_user` and `index_password`, as `python-pip` does.

## 3. uv itself

- **Which one**: a uv that the host has is used if it is new enough for the module (0.14.0). Otherwise the module installs its own version.
- **From where**: the archive of the release on GitHub, the static build (`musl`), which runs on every Linux of the lab. `file.download` checks it against a SHA-256 that is in the module, for x86_64 and arm64. The installation script of uv (`curl ... | sh`) is not used.
- **Where to**: `/usr/local/bin/uv`, as root. A uv that somebody else put there is not replaced: the module fails and says so, unless `version` is given.
- **Another version**: `version` and `sha256`, by architecture. Each release of the library brings a newer one.
- A host without a way to GitHub gets it from the package or image of the user, and the module uses that.

## 4. Projects

- The environment is made with `uv sync --locked`: if `uv.lock` does not fit `pyproject.toml`, it fails. Nothing on the host works out versions.
- The hashes are in `uv.lock`, and uv checks them.
- Without the group `dev`, unless `groups` names it.
- What the lock does not name is removed, also when somebody installed it by hand.
- Only wheels (`--no-build`). uv still builds the project itself, which is code of your own repository; tried with 0.14.0. `build = True` allows others.
- **When it changes something**: `uv sync --check --offline` says whether the environment is right, without the network. Tried with 0.14.0: it takes milliseconds and notices a package added by hand. So a second run and a simulation ask no index.

## 5. Versions of Python

- Without `python`, the environment gets the Python of the host, if the project allows its version, and no other is downloaded.
- With `python = "3.13"`, uv takes one of the host with that version, or downloads it: a build of `python-build-standalone`, whose checksums are in uv. It goes to the home of `user`; for `tool` to `/opt/uv`, which belongs to root.
- These builds get no updates from the distribution. The module takes a newer patch release only when uv is updated and `python` names it. The manual says so clearly.

## 6. Who runs what

- `project` and `environment` run uv as `user`, never as root, as `python-pip` does.
- `tool` runs as root, as its program is for all accounts, in directories that only root can write to. It takes an exact version and wheels only, so no code of a package runs while it is installed.
- The settings of uv in the home of `user` or in `/etc/uv` hold, but not where they would change what the lock says.

## 7. Threat model

| Threat | Mitigation | What remains |
| --- | --- | --- |
| Another uv is served in place of the real one | SHA-256 in the module, https, no script from the network | Whoever changes the library, which is why its tags are given in `load` |
| A package is replaced on the index | Hashes in `uv.lock` and in the file of requirements | `tool` and lists of `packages`, which have none |
| A downloaded Python is not the real one | Checksums in uv, https | Trust in those who build it |
| A downloaded Python gets old, with known holes | Only on request, and named in the manual | It is for the user to update it |
| A package runs code while it is installed, as root | Never as root for environments; wheels only for tools | The project's own build, as `user` |
| The password of an index gets out | In the environment of uv only | |
| `user` swaps files while root writes | Root writes only in `/usr/local/bin` and `/opt/uv` | |

## 8. Tests

Mocked operations for each function. Then on virtual machines of Debian 13, Ubuntu 24.04 and 26.04, AlmaLinux 9, Rocky Linux 10 and Alpine 3.23, with the index of the lab and with PyPI: applied twice, changed, removed and after a restart; a host without Python; uv missing, too old, and put there by somebody else; a lock that does not fit; a wrong hash; a package added by hand; Python 3.13 on AlmaLinux 9, which has 3.9; a service of systemd that starts a program from the environment, with SELinux on.

arm64 is not in the lab: its checksum is checked, and the program is not run.

## 9. To decide

1. Two modules side by side, and `environment` with the same arguments in both, so that a course changes from one to the other with its `load` line.
2. uv as a static program from its GitHub release, checked against a checksum in the module, in `/usr/local/bin`. One that the host has is used if it is new enough.
3. `project` works from `uv.lock` only, and never makes or changes one.
4. Other versions of Python are downloaded only when `python` asks for one.
5. `tool` installs programs for all accounts, as root, with an exact version and wheels only.

One release of the library, 0.18.0.

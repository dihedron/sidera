# What is left of the comparison with Ansible

Status: approved on 2026-12-30, with the points of section 9. Built in the library's 0.17.0, where the module `python` of section 3 has the name `python-pip`; `python-uv` stands beside it ([sidera-python-uv.md](sidera-python-uv.md)). In a simulation, `git` gives the new commit in the log of the run and not in its result, as a query takes no secrets. Backlog B-70. It goes on from [sidera-ansible-gaps.md](sidera-ansible-gaps.md), whose section 2 says why these are modules of the library and not plugins.

## 1. Purpose

| Task | Ansible | Here |
| --- | --- | --- |
| A checkout of a Git repository on a host | `git` | module `git` |
| Python packages for an application | `pip` | module `python` |
| Host keys that the programs of a host trust | `known_hosts` | module `ssh` |
| SELinux booleans, file contexts and ports | `seboolean`, `sefcontext`, `seport` | module `selinux` |
| Streams of dnf modules | `dnf` with `@nodejs:20` | `stream` in the module `redhat` |

All of them write files and run commands on the host. None needs a change of sidera itself.

## 2. `git`

```python
load("@library//git/git.star", "checkout")

checkout(h, url = "https://github.com/example/shop.git", dest = "/srv/shop", ref = "v2.4.1", user = "shop")
```

- It makes `dest` a checkout of `ref`: a tag, a full commit or a branch. The result has the commit before and after, and `changed` says whether to restart something.
- With a branch, each run takes its newest commit, and the result of a run depends on the day. The manual recommends a tag or a commit.
- `user` is required: Git runs as that account and never as root, since a repository can name programs that Git runs. Hooks are off.
- **Changes on the host** are not lost: with a changed file that Git tracks, it fails with `precondition` and names the files. `discard = True` throws them away. Files that Git does not track always stay.
- **Private repositories**: `token` for `https://`, or `ssh_key` with `host_keys` for `ssh://`. Both are secrets, live in the memory of the call or in a private file that the call removes, and never in `.git/config`, a URL or an argument. `host_keys` is required with SSH: a key is never taken on trust.
- Only `https://` and `ssh://`. `http://`, `git://`, `file://` and `ext::` are refused.
- A simulation asks the repository for the commit of `ref`, which changes nothing, and names both commits.
- `submodules = True` takes those too, from the same kinds of address.
- An existing `dest` that is not a checkout of `url` is refused, unless it is empty.

`git` on the host is not always the right way: `file.tree` sends a directory of the project, and the host then needs neither Git nor a way to the repository. The manual says when to use which.

## 3. `python`

```python
load("@library//python/python.star", "environment")

environment(h, path = "/srv/shop/venv", requirements = "shop/requirements.txt", user = "shop")
```

- Virtual environments only. Debian, Ubuntu and Alpine refuse `pip` in the Python of the system, and on the others it breaks tools such as `dnf`.
- `requirements` is a file of the project, or `packages = ["gunicorn==23.0.0"]` a list. Every package has an exact version (`==`).
- A file has to have the hash of each package (`--require-hashes`), as `pip-compile --generate-hashes` or `uv pip compile --generate-hashes` write them. `hashes = False` does without; a list has none.
- Only wheels, as building a package runs its code and needs a compiler. `build = True` allows it.
- `index` names another index; its user and password are a secret, and not in the URL.
- **When it changes something**: after an installation it keeps the hash of the requirements and what `pip freeze` says. If both are the same the next time, it does nothing and asks no index. Otherwise it installs, and removes what is no longer asked for.
- When the Python of the system was upgraded and the environment no longer starts, it is made again.
- It installs `python3` and what makes environments (`python3-venv` on Debian and Ubuntu).
- `user` is required, and the environment belongs to that account.

## 4. `ssh`

```python
load("@library//ssh/ssh.star", "known_host", "no_known_host")

known_host(h, name = "git.example.org", keys = ["ssh-ed25519 AAAA..."])
```

- It writes `/etc/ssh/ssh_known_hosts`, for every account, or with `user` the file of that account, as that account.
- `keys` are all the keys of `name`: others that the file has for it are removed, as a key that was replaced must not count any longer. `port` for one that is not 22.
- The keys are in the course or a secret. Nothing asks the host for its key: whoever sits between would give theirs.
- Entries with hashed names are found and replaced too (`ssh-keygen -F`).

This is for programs on the host, such as Git or `rsync`. The keys of the hosts that sidera itself signs in to are in the fleet.

## 5. `selinux`

```python
load("@library//selinux/selinux.star", "boolean", "context", "port")

boolean(h, "httpd_can_network_connect", True)
context(h, "/srv/www(/.*)?", "httpd_sys_content_t")
port(h, 8444, "http_port_t")
```

| Function | What it does |
| --- | --- |
| `boolean(h, name, value)` | Sets it now and for the next start |
| `context(h, pattern, type)`, `no_context(h, pattern)` | The rule of `semanage fcontext`, and `restorecon` on what the pattern covers |
| `port(h, port, type, protocol = "tcp")`, `no_port(...)` | `semanage port` |

- Enterprise Linux 9 and 10. It installs `policycoreutils-python-utils`, which has `semanage`.
- On a host without SELinux, or where it is off, they fail with `unsupported`. `permissive` is enough.
- `context` works on the part of the pattern before its first special character. A pattern where that is `/` or a directory directly below it, such as `/var(/.*)?`, is refused, as `restorecon` would go through the system.
- A port that the policy already gives to another type is changed only with `replace = True`. `no_port` and `no_context` remove what was added on the host, and never a rule of the policy.
- There is nothing to turn SELinux off, or to make a policy from the messages of the log.

`port` was not in the backlog. It uses the same tool, and is what a service on another port than its usual one needs first.

## 6. `stream`, in `redhat`

```python
stream(h, "postgresql", "16")
```

- It turns on one stream of a dnf module, before its packages are installed with `package.install`. `no_stream(h, name)` resets it.
- If another stream is on, it fails with `precondition`: with packages installed, a change is an upgrade or a downgrade that dnf does not support well. `switch = True` does it.
- Enterprise Linux 9. Version 10 has no streams, and there it is `unsupported`.

## 7. Threat model

| Threat | Mitigation | What remains |
| --- | --- | --- |
| A repository runs a program on the host, through a hook, a filter or `ext::` | Git runs as the account of the application, with hooks off and two kinds of address | What the application itself runs from the checkout |
| A tag or a branch is moved to other code | A full commit can be given | Whoever may push decides, with a branch or a tag |
| A token or a key stays on the host, or in the list of processes | Secrets only, through the environment or a private file that is removed, never in `.git/config` | An account `user` that is taken over during the call |
| Somebody between the host and a server gives their own key | Host keys are given, never fetched | |
| A package of Python is replaced on the index | Exact versions, and hashes for files unless turned off | Lists, and `hashes = False` |
| A package runs code when it is built | Wheels only, unless allowed, and not as root | What the application imports |
| A user swaps a directory for a link while root writes there | Everything in the directories of an account is done as that account | |
| A rule of SELinux opens more than was meant | Only named booleans, types and ports; a port of another type needs `replace` | The course chooses the type |

## 8. Tests

Mocked operations for each function. Then on virtual machines: Debian 13, Ubuntu 24.04 and 26.04, AlmaLinux 9 and 10, and Alpine for `git`, `python` and `ssh`; AlmaLinux 9 and 10 for `selinux`; AlmaLinux 9 for `stream`. Each is applied twice, changed, removed, and applied after a restart.

- `git`: a server in the lab over HTTPS with a token and over SSH with a key; a branch that moves; a changed file; a wrong host key; a repository with hooks. After each call neither a secret nor its file is left.
- `python`: an index in the lab; a wheel whose hash is wrong; a package added by hand; an upgrade of Python.
- `selinux`: a web server that answers on the port and serves the directory only once the rules are there.

## 9. Decided

1. Four new modules of the library, `git`, `python`, `ssh` and `selinux`, and `stream` in `redhat`. No operation of the core, and no plugin.
2. `git` never runs as root, and keeps changes made on the host unless told otherwise.
3. `python` makes virtual environments only, with exact versions, and wants hashes in a file unless told otherwise.
4. Host keys are always given and never fetched from the network.
5. `selinux` also has ports.

## 10. Order

`selinux` and `stream`; `ssh`; `git`; `python`. One release of the library for all.

# What Ansible has and sidera lacks

Status: **implemented**; approved on 2026-12-29, with the points of section 8. Backlog B-68 (operations) and B-69 (modules).

## 1. Purpose

An audit of 2026-12-29 looked for common tasks that take one line in Ansible and a script of one's own in sidera. This closes the most common ones:

| Task | Ansible | Here |
| --- | --- | --- |
| Copy a directory with its files | `copy`, `synchronize` | operation `file.tree` |
| Let SSH keys in | `authorized_key` | operation `user.authorized_keys` |
| Kernel parameters | `sysctl` | operation `system.sysctl` |
| Mounts and `/etc/fstab` | `mount` | operation `system.mount` |
| apt repositories, holds, debconf answers, a local `.deb` | `deb822_repository`, `dpkg_selections`, `debconf`, `apt` | module `debian` |
| dnf repositories, keys, version locks, a local `.rpm` | `yum_repository`, `rpm_key`, `dnf` | module `redhat` |
| Commands at set times on a host | `cron` | module `jobs` |
| Firewall | `iptables`, `firewalld`, `ufw` | module `firewall` |

Not here, and in the backlog as B-70: `git` checkouts, `pip`, `known_hosts`, SELinux booleans and file contexts, dnf modules.

## 2. Operation, module or plugin

`sidera-core-engine.md` §9 planned plugins `debian`, `redhat`, `sched` and `firewall`. They become **modules of the library**:

- All that they do is write files and run commands on the host. `file.content` and `cmd.ensure` do that, with a check first, a diff and a simulation.
- A plugin is a binary for each platform, with a repository, a signing key, releases and a pin in each project. A module is text that a course loads, and that people can read and review.
- A plugin is right where the work is on the controller, with a protocol or a library: LXD, OpenStack, Vault, SOPS.

What it costs: a module is Starlark and `sh`, so its values are checked by its own code and not by a schema, and its checks are marked *claimed* and not *known* (`sidera-operation-marks.md`).

The four in the core pass the rule of `sidera-ansible-builtin-assessment.md`: they need no particular distribution, a typical server needs them, and they do not depend on one vendor's tool. `file.tree` also has to read a directory of the project, which a module cannot. That document and §9 of the core spec say so too.

## 3. The operations

All of them check first, show a diff, run in a simulation, and fail with the kinds that the others use. They work on the systems that the core supports, except where noted.

### 3.1 `file.tree`

```python
file.tree(h, src = "shop/www", dest = "/srv/www", owner = "root", group = "www-data", mode = "0640", dir_mode = "0750", delete = True, _become = True)
```

- It makes `dest` the same as a directory of the project: directories, files, modes, owner. Without `delete`, what else is in `dest` stays. With it, that is removed.
- Files are compared by checksum, and only those that differ are sent, in one `tar` stream to a private directory next to `dest`. Each then takes its place in one step. The tree as a whole does not: for that, use a directory for each release and `file.link`.
- Without `mode`, a new file has `0755` if the one of the project is executable, and `0644` otherwise. A controller on Windows cannot tell, so there `mode` is required if `dest` lacks a file.
- The diff gives the numbers of files that are new, different and removed, and names the first 20 of each. For text files it shows no content.
- Refused: a symbolic link or a special file in `src`; `dest` being `/` or a directory directly below it, with `delete`; a link in `dest` where `src` has a directory; more than 10,000 files or 1 GiB.
- As root, a directory in `dest` that another account can write in is refused, as in `file.copy`, for each directory of the tree.
- Needs `tar`, or fails with `missing_tool`.

What building it settled:

- The private directory is **within** `dest`, not next to it: whoever may write in a tree need not be able to write in the directory above it, and `dest` can be a file system of its own.
- As root, `owner` can only be root, and `dir_mode` cannot let others write: the next run would refuse the tree that the first one made. A tree of another account is made with `_become = "www-data"`, in a directory that `file.directory` made for it.
- Without `delete`, a directory in `dest` that `src` does not have, such as `uploads` of the web server, may belong to anybody, as root does not work in it. With `delete` all of them count.
- Something else in the place of a file or a directory is always refused, not only a link where `src` has a directory.
- `delete` with a `src` that has no files is refused.
- Names with control characters or backslashes are refused in `src`; those that `delete` removes may have them.

An operation of its own, and not a directory as `src` of `file.copy`: removing files needs `delete`, the result is a list, and a typing mistake in `src` must not send a tree.

### 3.2 `user.authorized_keys`

```python
user.authorized_keys(h, user = "deploy", keys = ["ssh-ed25519 AAAA... ci"], _become = True)
```

- `keys` are lines as in the file, with options if wanted. `state` is `present` or `absent`. `exclusive = True` makes these the only keys. It refuses an empty list, which would lock everybody out.
- A key is compared by its type and its value. Another comment or other options change the line of that key, and add no second one.
- The file is `~/.ssh/authorized_keys` of the user, or `path` where `sshd` looks elsewhere. The directory gets `0700` and the file `0600`, both owned by the user.
- As root, it does not write through what the user can swap: `~/.ssh` and the file must be no links, and be owned by the user or by root; the file is written as that user where the host's `su` can do so without a login shell, and otherwise with the checks that `file.content` makes.
- What building it settled: everything in `~/.ssh` is read and written as the user, with `setpriv`, or `su` where there is none, and the shell `/bin/sh`, so that neither a link nor a login shell such as `nologin` matters, and there is no second way. A file given as `path` goes the way of `file.content`: its directory is not changed, and a new file belongs to the account of the call with the mode `0644`, as a user should not be able to change it there.
- `exclusive` also takes out lines that sidera cannot read as a key, as `sshd` may know kinds that Go does not. A second line of the same key goes too: `sshd` reads on when the options of the first one do not fit.
- A list, as people have more than one key, and `exclusive` means nothing for a single one.
- Each line is parsed with Go's SSH library before anything is sent, so a private key given by mistake is refused, and not repeated in the error.

### 3.3 `system.sysctl`

```python
system.sysctl(h, values = {"net.ipv4.ip_forward": "1", "vm.swappiness": "10"}, _become = True)
```

- It sets the parameters now, and for the next start in `/etc/sysctl.d/90-sidera.conf`, or in another `file` there. On the BSDs, and where there is no `sysctl.d`, it changes the lines in `/etc/sysctl.conf`.
- It sets those that it is given and leaves the others in the file. `absent = ["vm.swappiness"]` takes some out of the file; the running system keeps the value until it restarts.
- Values are compared without regard to white space, as the kernel prints tabs.
- If a file that is read later sets the parameter to another value, it fails with `precondition` and names the file: the value would be lost at the next start.
- In a container the kernel may refuse. That is `unsupported`. `live = False` writes the file only.

What building it settled:

- The kernel gets the values before the file does, so that the file never has one that it refuses. They are set in two rounds, as `net.ipv4.ip_forward` changes others, and then compared: a kernel that makes another value of one is an error, or each run would find it changed.
- `file` is a name and not a path. systemd does not read `/etc/sysctl.conf` unless a link in `sysctl.d` leads there, so what it says counts on other systems only.
- A pattern such as `net.ipv4.conf.*.rp_filter` in another file is no conflict: a name wins over a pattern.
- A small system with systemd may have no `/etc/sysctl.d`: it is made.

### 3.4 `system.mount`

```python
system.mount(h, path = "/srv/data", src = "UUID=0b1c...", fstype = "ext4", options = ["noatime", "nofail"], _become = True)
```

| `state` | What it ensures |
| --- | --- |
| `mounted` | a line in `/etc/fstab`, and mounted now; the default |
| `configured` | the line only |
| `unmounted` | not mounted now; the line stays |
| `absent` | neither |

- Only the line with that `path` changes. The other lines and the comments stay as they are.
- The directory must exist: `file.directory` makes it. It must be empty if nothing is mounted there yet, unless `cover = True`, as a mount hides what is in it.
- When options change on a mounted file system, it is mounted again with them (`mount -o remount`). Another `src` on a mounted path is refused: unmount it first.
- A new line is mounted before it is written, so that `/etc/fstab` has no line that does not work. `configured` has only `findmnt --verify` to go by, where the host has it. A host with a wrong line may not start: the documentation recommends `nofail` for everything that the system can do without.
- `/`, `/usr`, `/var`, `/etc` and `/boot` cannot be unmounted or removed.
- `password=` in the options is refused, as every account can read `/etc/fstab`: use a file with the credentials.
- It makes no file system: that erases a disk, and needs an operation that says so.

What building it settled:

- `ro`, `nodev`, `nosuid`, `noexec` and `noatime` are compared with what is mounted too, so that a remount by hand is put right. Other options are known from the line only.
- After it mounts, it looks: an option that the file system did not take is set by mounting again, which BusyBox needs for a bind mount that is read only, or else is an error. If the line cannot be written, what was mounted is unmounted.
- Options that only `fstab` knows (`noauto`, `nofail`, `_netdev`, `x-...`) change the line without mounting again.
- `configured` with `nofail` or `noauto` only warns if `findmnt` finds the line wrong, as the host starts with it. `findmnt` sees that line alone: errors in others are not ours.
- Also `/dev`, `/proc`, `/sys` and `/run` cannot be unmounted or removed. Two lines with the same path are refused. The path must have no symbolic link in it, as the tables of the kernel name the real one, and as root no directory above it may be open to other accounts.
- systemd reads `/etc/fstab` again after a change (`daemon-reload`), or it could unmount what it does not know.
- The BSDs do not say which device a label or a DUID stands for, so there the line decides whether the right one is mounted. Their `fstab` takes no blanks in names, and needs `rw` or `ro` in the options: `rw` is added.

## 4. The modules

They have functions, and no courses, as `platform` does. They follow the rules of the library: tests without a host, scripts in files, a manual, everything documented for the editor, and a lab before a release. All of them need root.

### 4.1 `debian`

```python
load("@library//debian/debian.star", "hold", "repository")

repository(h, name = "postgresql", uris = ["https://apt.postgresql.org/pub/repos/apt"], suites = ["noble-pgdg"], components = ["main"], key = "keys/postgresql.asc")
hold(h, ["postgresql-16"])
```

| Function | What it does |
| --- | --- |
| `repository(h, name, uris, suites, components, key, ...)`, `no_repository(h, name)` | A deb822 file `/etc/apt/sources.list.d/NAME.sources`, with its key in `/etc/apt/keyrings` and `Signed-By`, and `apt-get update` if it changed |
| `hold(h, names)`, `unhold(h, names)` | `apt-mark` |
| `answers(h, package, values)` | Answers for debconf, before the package is installed. With the package there it does nothing: packages erase passwords once they have used them, so that nobody can compare them |
| `deb(h, src, package, version)` | Installs a `.deb` of the project, with what it depends on, unless that version is there |
| `autoremove(h)` | Removes what no package needs any more, and names it |

- `key` is a file of the project, which is reviewed like the course. There is no key from a URL. `trusted=yes`, which turns signatures off, cannot be set.
- A user and password go to `/etc/apt/auth.conf.d`, readable by root only, never into the URL.

What building it settled, for both modules:

- The functions are loaded by their names, as from the other modules: the editor does not show the documentation of a function within a `struct`.
- Keys are text, not binary, so that a review can read them.
- `apt` goes on with the old lists when a repository fails. The module drops them after a change, so that the next run tries again.
- Two files that name one repository with different keys stop `apt` altogether. The module takes its own out again, and names the conflict.
- `unhold` goes through `dpkg`, as `apt-mark` does not know a package whose repository is gone.
- `dnf` does not check the signature of a local file unless it is told to: `rpm` tells it. `lock` refuses a package that is not installed, as it would lock whatever the repositories have.

### 4.2 `redhat`

| Function | What it does |
| --- | --- |
| `repository(h, name, title, baseurl or metalink, key, ...)`, `no_repository(h, name)` | A file `/etc/yum.repos.d/NAME.repo`, with `gpgcheck=1` and its key in `/etc/pki/rpm-gpg` |
| `key(h, src)`, `no_key(h, src)` | Imports a key of the project into rpm, or removes it |
| `lock(h, names)`, `unlock(h, names)` | `dnf versionlock`, whose plugin it installs |
| `rpm(h, src, package, version)` | Installs a `.rpm` of the project, with what it depends on. The key that signed it must be imported |

`gpgcheck` cannot be turned off. A user and password go into the `.repo` file, which is then readable by root only.

### 4.3 `jobs`

```python
job(h, name = "backup", argv = ["/usr/local/bin/backup", "--all"], at = "30 2 * * *", user = "backup")
no_job(h, "backup")
```

- With systemd it writes a service and a timer, `sidera-job-NAME`. Elsewhere it writes a marked line in the crontab of the user. `backend` chooses one of them.
- `at` has the five fields of cron, as a schedule of `sidera serve` does. A day of the month together with a day of the week is refused: cron runs on either, and systemd on both.
- `argv` and not a line for a shell. The module quotes it for each of the two, `%` too.
- `zone`, `catch_up` (after the host was off) and `jitter` are for systemd only, and `unsupported` with cron.
- The output goes to the journal, or with cron to its mail.
- To run a course at set times, use a schedule of `sidera serve` instead. A job runs on the host, also when no server reaches it.
- What building it settled: a job is removed where it was when it moves between systemd and cron or to another user, or it would run twice. A host with cron where no cron daemon runs is refused. The timer has `AccuracySec=1s`, as systemd may otherwise be a minute late.

### 4.4 `firewall`

```python
opened(h, port = 5432, source = "10.0.0.0/24")        # in the firewall that is there
rules(h, accept = [{"port": 22, "source": "10.0.0.0/8"}, {"port": 443}])   # one of its own
```

- `opened` and `closed` change one rule of `firewalld` or `ufw`, now and for the next start, whichever runs. If neither does, they fail, as they would otherwise seem to protect something.
- `rules` makes a table `inet sidera` of nftables that drops what comes in unless it is listed. Replies, loopback, and the ICMP that IPv4 and IPv6 need are always accepted. It is loaded in one step, checked with `nft -c` first, and loaded again at each start.
- It refuses to work beside `firewalld`, `ufw` or another table that drops, as a packet must pass all of them. `replace = True` turns `firewalld` or `ufw` off once the new table is loaded.
- **It does not lock sidera out.** The module asks the host for the address and the port of its own SSH connection, and refuses rules that would not accept a new one like it, also in a simulation. With a jump host that is the address of the jump host.
- It covers what comes in for the host itself. Ports that Docker publishes are forwarded and pass by it; the manual says so.
- Debian, Ubuntu and Enterprise Linux at first.

What building it settled:

- `no_rules` removes the table, as there was no way back.
- `closed` refuses to remove a rule that lets sidera's own connection in.
- The table has a service of its own, `sidera-firewall`, tied to `nftables.service`: that one removes all tables when it starts.
- `replace` does not help beside a table of nftables that somebody else made: only `firewalld` and `ufw` can be turned off.

## 5. Threat model

| Threat | Mitigation | What remains |
| --- | --- | --- |
| A user swaps a file or directory of theirs for a link while root writes there | `user.authorized_keys` writes as the user, or refuses links and foreign owners; `file.tree` refuses directories that others can write in | |
| `file.tree` with `delete` removes what it should not | `/` and the directories directly below it are refused, links are not followed, other file systems are not entered, a simulation names what would go | A wrong `dest` further down is the course's mistake |
| A name in `src` or in the `tar` stream leaves `dest` | Names come from walking the project, are checked for `..`, and the stream is unpacked in a private directory | |
| A hostile repository of packages | The key is a file of the project, bound to that repository; signatures cannot be turned off | Whoever holds the key of a repository is root on the host, as with any package |
| Credentials of a repository, or answers for debconf, leak | Secrets only, as `secret_env` or `secret_data`; files for root only; never in arguments | |
| A value breaks out of a file: a line break in a repository, a job or a key | Each value is checked against what its field may hold, with a fuzz target for the operations and tests for the modules | |
| Rules of the firewall lock everybody out | The check of section 4.4 | Other people's ways in are not known to sidera; a firewall in front of the host neither |
| A line in `/etc/fstab` keeps the host from starting | Mounted before it is written; `findmnt --verify` | A disk that is gone later, without `nofail` |
| A key of the wrong person is let in, or the last one taken out | The diff shows type, fingerprint and comment; an empty exclusive list is refused | |

## 6. Tests

- Operations: the conformance test (a second run changes nothing, a simulation says what a run does), run under dash and BusyBox; fuzz targets for the lines of `authorized_keys`, `fstab` and `sysctl.conf`. Whatever is not ours in a file must stay byte for byte.
- `make lab`, `make lab-vms` and `make lab-bsd`, with a disk of its own for `system.mount` and a restart after it and after `system.sysctl`.
- Modules: tests with mocked operations. On LXD virtual machines with Debian 13, Ubuntu 24.04 and 26.04, AlmaLinux 9 and 10, and Alpine for `jobs`: applied twice, then a restart, then removed.
- The firewall: a port that is not listed does not answer from another machine, one that is does, also after a restart and after `nftables` was restarted. Rules without SSH are refused.
- A black-box comparison with Ansible's modules on the same cases comes with B-27.

## 7. Steps

1. `file.tree` and `user.authorized_keys`, in one release of sidera (done).
2. `system.sysctl` and `system.mount`, in the next (done). The CIS modules of the library then use the first of them.
3. `debian` and `redhat`, in one release of the library. They need nothing of 1 and 2.
4. `jobs`, then `firewall`.

They come after B-47 (`approve()`).

## 8. Approved

1. Modules of the library, not plugins, for `debian`, `redhat`, `jobs` and `firewall`.
2. `file.tree` as an operation of its own, not a directory in `file.copy`.
3. `user.authorized_keys` with a list, not `authorized_key` with one.
4. Signatures of packages cannot be turned off, and keys are files of the project.
5. `firewall.rules` owns its table and refuses to work beside another firewall.

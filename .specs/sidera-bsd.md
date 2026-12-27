# FreeBSD, OpenBSD and NetBSD targets

- **Status:** Approved (2026-12-26)
- **Backlog:** B-10, and the BSD part of B-39
- **Code:** `internal/std/sh`, `internal/remote/sh`, `test/lab`; then `sidera-module-library`
- **Related specs:** `sidera-core-engine.md` §10, `sidera-lab.md`, `sidera-module-platforms.md` §6

## 1. Goal

The core operations work on FreeBSD, OpenBSD and NetBSD as they do on Linux. Where sidera itself runs does not change.

The library then runs each module on the systems its software has native binaries or packages for (section 6). A module does not have to run on all three.

Versions: those the projects support when a release of sidera is made. Today FreeBSD 15.2, OpenBSD 8.0 and NetBSD 11.1, on amd64.

Not goals: Linux binaries through FreeBSD's emulation; DragonFly BSD; jails; NetBSD packages built from source; arm64 in the lab.

## 2. What was found

On 2026-12-26, sidera 0.10.3 ran each operation twice, as root, on one virtual machine of each system, made from the official images.

| Operation | FreeBSD | OpenBSD | NetBSD |
|---|---|---|---|
| `file.content`, `line`, `directory`, `link`, `copy`, `absent`; `facts` (os, hardware, net, mounts), `facts.getent` | works | works | works |
| `file.unpack(strip = 1)` | works | fails: `tar` has no `--strip-components` | works |
| `file.download(via = "target")` | fails: no `curl` or `wget` | same | same |
| `facts` (packages, services) | nothing, with a warning | same | same |
| `user.group` | fails: needs `pw` | works | works |
| `user.user` | **hangs** until the deadline: its `adduser` asks questions | works, but for groups, `system` and passwords | the same limits |
| `user.user(system = True)` | hangs | fails: `useradd -r` wants a range | **wrong, with no error**: an ordinary user, uid 1000 |
| `service.service(state)`, `service.restart` | works for enabled services | fails: no `service` | works for enabled services |
| `service.service(enabled)` | fails | fails | fails |
| `system.hostname` | **lost at the next boot, with no error**: it writes `/etc/hostname`, which no BSD reads | same | same |
| `pkg.package` | not run; the scriptlet knows none of their package managers | same | same |
| `_become` | the base system has no `sudo` | `doas` is there, without a configuration | no `sudo` |

The entries in bold are defects of today's sidera, not only missing features: it should at least have refused.

The other file operations, `system.reboot` and password hashes have not been tried through sidera.

## 3. Design

### 3.1 Which system it is

`srlib.sh` gains `sr_os`, which prints `uname -s`. A scriptlet branches on it where the same tool name means different things: `adduser`, `useradd` and `service` do. Elsewhere scriptlets go on testing for tools.

`os.family` stays `freebsd`, and `openbsd` and `netbsd` join it. `os.id` and `os.version` come from `uname` where there is no `/etc/os-release`.

`PATH` for scriptlets gains `/usr/pkg/sbin:/usr/pkg/bin` at its end, for NetBSD's packages.

### 3.2 Services

`backend.sh` gains three backends, tested for ahead of `sysv`:

| | `freebsd` | `openbsd` | `netbsd` |
|---|---|---|---|
| known | `/etc/rc.d`, `/usr/local/etc/rc.d` | `rcctl get NAME` | `/etc/rc.d` |
| enabled | `service NAME enabled` | `rcctl get NAME status` | `rcvar` of the script |
| enable, disable | `service NAME enable`, `disable` | `rcctl enable`, `disable` | the line `NAME=YES` or `NAME=NO` in `/etc/rc.conf.d/NAME` |
| start, stop | `onestart`, `onestop` | `rcctl -f start`, `rcctl stop` | `onestart`, `onestop` |

- `state = "started"` starts a disabled service too, as on systemd. Plain `start` does not: on FreeBSD it even exits with 0 without starting anything.
- After a start, the scriptlet checks that the service runs, and fails if it does not.
- `/etc/rc.conf.d/NAME` is read after `/etc/rc.conf`, so NetBSD's main file is never edited. Other lines in the small file stay.
- NetBSD's packages leave their rc.d scripts in `/usr/pkg/share/examples/rc.d`. sidera does not copy them: the course does, with `file.link` or `file.content`.

### 3.3 Packages

| | FreeBSD | OpenBSD | NetBSD |
|---|---|---|---|
| tool | `pkg` | `pkg_add`, `pkg_info`, `pkg_delete` | `pkgin`; `pkg_info` to look |
| first use | `pkg bootstrap -y`, if it is missing | none | `pkg_add pkgin` from the project's CDN, only if `pkgin` is missing |
| `version` | refused, as with pacman, unless it is installed already | same | same |
| `latest` | `pkg upgrade NAME` | `pkg_add -u NAME` | `pkgin install NAME`, after a refresh |

- OpenBSD offers flavours of some packages: `rsync` is ambiguous, and `rsync--` is the plain one. The name is passed as it is given, and the error lists the choices.
- `pkg_add` exits with 0 when a package does not exist. The check after the change, which `package.sh` already makes, catches it.
- Installing `pkgin` is a change of its own in the diff.

### 3.4 Users and groups

- **FreeBSD:** `pw`, never `adduser`.
- **OpenBSD and NetBSD:** `useradd` with the options they have. `system = True` passes the range `100..999`, and the login group is given explicitly, because NetBSD puts new users in `users`.
- **Leaving a group:** `pw groupmod -d` on FreeBSD, and `usermod -S` on OpenBSD with the groups that stay. NetBSD has no tool for it: the operation refuses before it changes anything, as BusyBox does (B-15).
- **Passwords:** the hash is in `/etc/master.passwd`. FreeBSD takes it on standard input (`pw usermod -H 0`). On the other two, `usermod -p` would show it to every user in `ps`, so the change goes through `vipw`, with an editor script that reads the hash from a private file.
- **Kinds of hash:** each system knows its own. OpenBSD knows bcrypt (`$2b$`) only, so a `$6$` hash there would lock the account. The scriptlet refuses a kind that the system does not know.

### 3.5 The rest

- **`file.unpack`:** where `tar` has no `--strip-components`, it unpacks in the private directory it already makes and moves the content from there. `tar -s` rewrites names by a pattern, which may touch the targets of links as well.
- **Downloads by the target:** `sr_fetch` gains `fetch` (FreeBSD) and `ftp` (OpenBSD, NetBSD), only with a checksum, as for `wget`.
- **`system.hostname`:** `sysrc hostname=` on FreeBSD, or in `/etc/rc.conf.d/hostname`, which wins over `rc.conf` and which cloud images have, `/etc/myname` on OpenBSD, `hostname=` in `/etc/rc.conf` on NetBSD, together with `hostname NAME`. `/etc/hostname` is no longer written there.
- **`facts`:** packages from `pkg query` and `pkg_info`; services from `service -l`, `rcctl ls` and `/etc/rc.d`.
- **`_become`:** no new method. `sudo` and `doas` are packages on FreeBSD and NetBSD; OpenBSD needs an `/etc/doas.conf`. The manual shows how, and logging in as root needs neither.
- **Reading the scriptlet:** when it has data of its own on standard input, the scriptlet is read byte by byte where `dd` has no `iflag=fullblock`, as on OpenBSD and NetBSD. 4 MiB took 4 and 11 seconds there, so the 20 KiB or so of a scriptlet do not matter. The data itself is not read this way.

## 4. Threat model

| Threat | Mitigation |
|---|---|
| Another account changes a path that root writes to. `sr_trusted_parent` trusts groups with a number below 1000, but for 100, the `users` of Linux. On OpenBSD `users` is 10 | On OpenBSD, 10 counts as an ordinary group; a test has a directory that this group can write to |
| A password hash shows in `ps` | Never an argument: standard input or a private file (3.4) |
| A hash that the system does not know locks an account, or opens it | Refused before any change |
| Installing `pkgin` fetches a program with no signature to check | HTTPS only, from the project's CDN, only if it is missing. The manual says so, and an image with `pkgin` avoids it |
| `ftp` and `fetch` follow a redirect from HTTPS to HTTP | Only with a checksum |
| `rm -rf` follows a link that another account plants meanwhile | `keep_out` already covers every `rm` but GNU's; the same race runs on the three systems too. On OpenBSD it can leave a directory that only `fsck` removes: `file.absent` then fails, and what root has is untouched |
| A damaged `/etc/master.passwd` locks everybody out | `vipw` takes the lock, checks the file and rebuilds the database |
| A lab image was tampered with | Each image is checked against a SHA-256 or SHA-512 kept in the repository |

## 5. The lab

`test/lab/bsd` holds the three machines, in an LXD project of their own (`sidera-lab.md` §6). LXD runs all three with its legacy BIOS. Their images are made once, by a script, from the official ones:

- FreeBSD: the cloud image, which reads cloud-init's data;
- OpenBSD: the installer with a response file;
- NetBSD: the live image, prepared over its serial console.

LXD has no agent on a BSD, so the plugin cannot read the host keys: the script records them when it makes an image.

`TestMachines` runs the same suite on the three. Its checks use GNU `stat`, `/etc/shadow` and `/proc`, and are changed to what every system has. CI keeps running the containers only: the scriptlets' new branches also get unit tests, with fake tools in the `PATH`.

## 6. The library

`platform/platform.star` gains the three families, with rc.d templates. Each module then declares what it supports:

| Module | FreeBSD | OpenBSD | NetBSD | Why |
|---|---|---|---|---|
| `openbao` | yes | yes | yes | The project publishes binaries for all three; 2.7.4 starts on each (`bao version`) |
| `etcd` | yes | no | no | FreeBSD packages it; the other two have no current one |
| `kafka` | yes | no | no | FreeBSD packages 4.3.2; OpenBSD has no package, and NetBSD's is 1.1.0 |
| `iam` | yes | yes | no | Keycloak and OpenLDAP are packaged on both; NetBSD has OpenLDAP but no Keycloak |
| `patroni` | later | later | no | OpenBSD packages Patroni but not etcd, FreeBSD etcd but not Patroni: neither has the whole |
| `cis` | no | no | no | Written for one system each |

`openbao` came first, on clusters of one system and on mixed ones, Linux included. `kafka` and `iam` followed.

## 7. Order of work

1. The lab's three machines, and `TestMachines` on them, with the failures of section 2 as its first result. Done on 2026-12-26.
2. Refusing or fixing what is wrong without an error today: `user.user` on FreeBSD and NetBSD, `system.hostname`. Done on 2026-12-26.
3. Services, packages, users, and the rest of section 3. Done on 2026-12-26.
4. The manual and the README; a minor release of sidera, 0.11.0.
5. The library: `platform/platform.star` and `openbao`, then a release (done on 2026-12-26, 0.8.0); then `etcd` and `kafka` on FreeBSD, and `openldap`, `keycloak` and `iam` on FreeBSD and OpenBSD (done on 2026-12-27, 0.10.0).

## 8. Acceptance

- `TestMachines` passes on the three systems: every operation changes something the first time and nothing the second, or refuses before it changes anything, with a message that names the reason. `system.reboot` and the host name after it are part of this.
- The Linux machines and containers still pass.
- An OpenBao cluster of three hosts, one of each BSD, and one that mixes them with Linux, pass the library's drill and a second run that changes nothing.

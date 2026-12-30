# Modules `sudo` and `base`

Status: approved on 2026-12-30, with the four decisions of section 7, and built the same day: section 8 says what building settled. Backlog B-73. Modules of [sidera-module-library](https://github.com/dihedron/sidera-module-library), by the rule of [sidera-ansible-gaps.md](sidera-ansible-gaps.md) §2.

## 1. Purpose

Two things that nearly every server needs, and that a course does with `file.content` today, each time a little differently: who may act as another user, and the time zone, the language and the time servers.

- `file.content` with `validate = ["visudo", "-cf", "{}"]` keeps a broken file out. It does not see a rule that gives away more than was meant, nor one that locks sidera itself out.
- The time zone, the locales and the time servers are in different files on each family, and some need a command afterwards.

## 2. `sudo`

```python
load("@std//sudo/sudo.star", "rule")

rule(h, name = "deploy", users = ["deploy"], groups = [], commands = ["/usr/bin/systemctl restart shop"],
     as_user = "root", password = False)
no_rule(h, name = "deploy")
```

- One file for each rule: `/etc/sudoers.d/sidera-NAME`, with mode 0440, or `/etc/doas.d/sidera-NAME.conf` where `doas` is installed and `sudo` is not (Alpine).
- `commands = ["ALL"]` has to be written out: there is no default.
- `password = True` is the default.
- `setenv` and `noexec` are options. Aliases, `Defaults` and negations such as `!/bin/sh` are not: a list of what is forbidden never holds.

What it refuses:

1. A command without a full path, with a blank that is not between arguments, or with a character that sudo or doas could read in its own way. The module escapes those that it takes.
2. A `*` in a command: it matches blanks and slashes too, so `/bin/cat /var/log/*` reads any file. `wildcards = True` allows it, with a warning.
3. A command that somebody else than root can change, the file itself or a directory above it. On the host, so that a simulation sees it as well.
4. A file that `visudo -c` refuses, looked at together with the other files, as an alias of another one can break it.
5. A change after which the user that sidera signs in with can no longer become root, if it could before. sidera tries it, and the host brings the old file back by itself (section 8).

Programs that lead to a shell (`vi`, `less`, `find`, `tar`, ...) are not refused: no list of them is complete. The manual says so.

## 3. `base`

```python
load("@std//base/base.star", "locale", "time_servers", "timezone")

timezone(h, "Europe/Rome")
locale(h, "it_IT.UTF-8", others = ["en_US.UTF-8"])
time_servers(h, ["ntp1.example.com", "ntp2.example.com"])
```

**`timezone`** points `/etc/localtime` at the file of the zone, and writes `/etc/timezone` where it is used. If the zone has no file, it says which package has them (`tzdata`). Services keep the old zone until they restart; the result says so.

**`locale`** makes the locales and sets the default for new sessions.

| | Makes them | The default |
| --- | --- | --- |
| Debian, Ubuntu | a line in `/etc/locale.gen`, `locale-gen` | `/etc/default/locale` |
| Enterprise Linux | the package `glibc-langpack-XX` | `/etc/locale.conf` |
| Alpine | refused, see below | |

On Alpine, UTF-8 works without a locale. The package `musl-locales` translates the names of days and months, the form of a date and the messages of the C library, for 16 locales. The order of text, the decimal separator and the currency stay those of `C`, and a locale that the package lacks is taken for English without an error (tried on Alpine 3.23). So `locale` refuses it there and says what is missing, rather than report a success that is half of one.

**`time_servers`** configures what the host has: `chrony`, or `systemd-timesyncd`. If it has neither, it installs `chrony`. If both run, it is refused, as they would work against each other. It writes the servers into `chrony.conf`, between two marks, and turns the others in the files of `chrony` off, unless `keep = True`. For `systemd-timesyncd` it writes a file of its own. It then waits until one server has answered, and fails with the names of those that did not. In a container it is refused: the clock belongs to its host.

The servers of the distribution are off because the list is meant as the whole list. `chrony` picks among all that it has: a host could follow a public server beside those given, hosts could follow different ones, and on a closed network they would go on asking the internet. Two things come with it, and the manual says both:

- There is no fallback: if all the given servers fail, the clock runs free.
- Where the distribution names its servers in `chrony.conf` itself, that file changes, so an upgrade of the package may ask about it, or leave its new version beside it.

`systemd-timesyncd` asks its built-in servers only if it has no others, so nothing has to be turned off there.

## 4. Not here

Hostname (`system.hostname`), kernel parameters (`system.sysctl`), users and keys: the core has them. The keyboard and the console. A module that does "all a new server needs": each organisation has its own list, and a course says it in ten lines.

## 5. Threat model

| Threat | Mitigation | What remains |
| --- | --- | --- |
| A rule gives more than was meant | No wildcards, no negations, full paths, commands that only root can change | Commands that lead to a shell |
| A name or a command breaks out of its line | Each value is checked against what its field may hold | |
| Everybody is locked out of root | `visudo -c` on the whole, and point 5 above | Other users' rules are only as good as what they say |
| A false time server shifts the clock, and with it certificates and logs | Several servers; `chrony` compares them. The manual recommends NTS | NTP without NTS can be forged on the way |

## 6. Tests

Mocked operations for each family; then on virtual machines with Debian 13, Ubuntu 24.04 and 26.04, AlmaLinux 9 and 10 and Alpine: applied twice, changed, removed, restarted. For `sudo`, each refusal has a case of its own, and a user tries what the rule allows and what it does not.

## 7. Decided

1. Two modules, `sudo` and `base`, rather than one.
2. `*` in a command is refused unless the course asks for it.
3. `base` turns the time servers of the distribution off unless the course keeps them.
4. `locale` is refused on Alpine, rather than do half of it.

## 8. What building settled

- **The undo is that of the module `firewall`.** A script may not run `su` or `doas`, as sidera cannot read what they run (`sidera-module-tools.md`). So the host keeps the old rule and brings it back after a minute, unless sidera has become root again in between, the way it always does. This also covers a password, `doas`, and a run that is killed. A restart of the host in that minute ends the undo.
- **A command without arguments allows none.** `sudo` takes it for any arguments; the module writes `""`, or `args` for `doas`. `"/usr/bin/id *"`, with `wildcards = True`, allows any.
- **`sudo-rs`** (Ubuntu 26.04) refuses a `*` inside an argument, and takes one alone at the end. `doas` has neither.
- **`doas` cannot judge the files of `/etc/doas.d` together**, so its arguments are written in quotes, which leaves nothing to misread.
- **`chrony.conf` is changed on every family**: Enterprise Linux and Alpine have no directory for more files, and the servers of Debian and Ubuntu 24.04 are in the main file. Those of Ubuntu 26.04 are in `sources.d`, and are turned off there.
- **`nts = True`** asks the servers to prove who they are. The threat model recommends it, so a course can ask for it.
- **If no time server answers, the old ones come back**, rather than leave a clock with none.
- **`/etc/chrony` on Alpine** belongs to the account of `chronyd`. The module gives it to root, before root writes there.

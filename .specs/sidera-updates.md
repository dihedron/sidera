# Updates of the operating system

Status: **implemented**; approved on 2026-12-29, with the points of section 9. Backlog B-71. A module of the library; it follows [sidera-ansible-gaps.md](sidera-ansible-gaps.md), sections 2 and 4.

## 1. Purpose

Every fleet needs its packages brought up to date, often. Today a course can name packages with `pkg.package(state = "latest")`, but it cannot say "all of them", "only the security updates", or "restart if that is needed". Whoever wants that writes a script for each package manager.

```python
load("@library//updates/updates.star", "apply", "pending", "restart")

def one(h):
    done = apply(h, security = True)
    restart(h)
    wait_for(h, condition = "port", port = 443)
    return done

def main(ctx):
    return serial(ctx.fleet.group("web"), one, batch = 1)
```

Together with a schedule of `sidera serve` this patches a fleet every week, in a window, a few hosts at a time, with a logbook of what went from which version to which.

Not here:

- going to the next release of a distribution (Ubuntu 24.04 to 26.04, Enterprise Linux 9 to 10);
- installing updates by itself, without sidera, as `unattended-upgrades` and `dnf-automatic` do;
- a mirror or a snapshot of the repositories, which is the only way to give the same versions to hosts that are updated on different days;
- the BSDs, whose base system is updated in another way.

## 2. Functions

| Function | What it does |
| --- | --- |
| `pending(h, security = False)` | Asks only. A list with `name`, `old`, `new`, `security` and `held` for each package that has a newer version |
| `apply(h, security = False, exclude = [], removals = [], timeout = "1h")` | Installs them. Returns the same list, of what changed |
| `restart_reasons(h)` | Asks only. Why the host should restart; empty if it need not |
| `stale(h)` | Asks only. The services that still run with files that an update replaced |
| `restart(h, services = True, timeout = "10m")` | Restarts the host if there is a reason. Otherwise, with `services`, it restarts the stale services. Returns `"host"`, `"services"` or `""` |

And one course, `updates/update.star`, for those who need no course of their own: hosts, how many at a time, security only or all, restart or not, and a port that must answer before the next hosts.

Systems: Debian, Ubuntu, Enterprise Linux and Alpine. Others fail with `unsupported`.

## 3. Finding and installing updates

- The lists of packages are refreshed first, in a simulation too: this changes nothing that is installed. If a repository does not answer, that is an error. Going on with old lists would say "nothing to do" when there is something.
- **Held packages** are never touched. `pending` shows them with `held`, as an update that waits behind a hold is easily forgotten.
- **Nothing is removed** unless its name is in `removals`. The package manager works out the whole change first. If it would remove anything else, the call fails with `precondition` and names it, before anything changes.
- Configuration files that somebody changed are kept. New files that a package left beside them (`.dpkg-dist`, `.rpmnew`) are in the log of the call.
- `apt` asks no questions, and `needrestart`, which Ubuntu Server has, is told to leave services alone: `restart` decides about them.
- A package manager that is busy is waited for, for two minutes, as in `pkg.package`.
- A run that was cut off may leave packages half installed. `dpkg --configure -a` puts that right at the start of the next call.
- With systemd, the package manager runs as a unit of its own, `sidera-updates`, and the call waits for it. A lost connection or a cancelled run then does not stop it in the middle. The next call finds the unit and waits for its end first. Alpine has no such thing, and `apk` repeats what it did not finish.

## 4. Only security updates

| System | How |
| --- | --- |
| Debian, Ubuntu | Every repository but those of security is given a negative priority, in a file for this one call. `apt` then offers what they hold, and no newer version from elsewhere |
| Enterprise Linux | `dnf upgrade --security`, from the notices in the repositories |
| Alpine | `unsupported`: its repositories do not say which updates are for security |

Looking for `security` in the lines of `apt` is not enough: when a newer version is in the normal updates, `apt` offers that one, and the line does not mention security any more. Both ways gave the same packages on Ubuntu 24.04 and 26.04 on 2026-12-29, but only because no such case was there.

A repository of a third party that marks nothing, such as those of Docker or PostgreSQL, is not covered on either family. The manual says so, and `pending` without `security` shows the rest.

## 5. Does the host have to restart?

No system answers this alone. Ubuntu writes `/run/reboot-required` only with a package that small images lack, Debian does not by default, and `dnf needs-restarting` is a plugin that the container image of Rocky Linux 9 does not have. So the module looks itself, with the same rules everywhere:

1. The kernel that runs is not the newest one installed, or its modules are gone.
2. One of the packages that only a restart renews was installed after the host started: the C library, systemd or another init, D-Bus, the microcode, the firmware.
3. `/run/reboot-required` exists.

Each reason is a line of text, such as `linux-image-6.12.57 is installed, 6.12.48 runs`. In a container, 1 does not count.

A service is stale if one of its processes still has a file open, as a program or a library, that was deleted or replaced. `/proc` says so, and the control group names the service. Not restarted, but reported: `dbus`, the login manager and the service through which sidera is connected, except `sshd`, whose connections survive.

## 6. Threat model

| Threat | Mitigation | What remains |
| --- | --- | --- |
| A bad update takes the whole fleet down | `serial` with a check after each host; the course of the module stops at the first host whose port does not answer | The first host. Nothing goes back by itself |
| An update removes a package that the host needs | Refused unless it is in `removals` | |
| An interrupted update leaves the host broken | A unit of its own, and repair at the start of the next call | A power failure in the middle |
| A hostile mirror | Signatures of the package manager, which the module never turns off | Old but signed lists; `apt` refuses those that have expired, `dnf` does not by default |
| The host does not come back after a restart | `system.reboot` fails, and `serial` stops | Needs a console |
| "Security only" gives a false sense of safety | The manual names what is not covered; `pending` shows the rest | |
| Names from the output of a package manager reach a script | They are passed as arguments, after a check of their form | |

## 7. Tests

- With mocked operations, and the parsers with recorded output of each system, among it a package that is held, one that would be removed, and one whose newer version is not in the security repository.
- In containers, from old images: `pending`, `apply` twice (the second time nothing), security only, an exclusion, a held package, a removal that is refused, a repository that does not answer.
- On virtual machines with Debian 13, Ubuntu 24.04 and 26.04, AlmaLinux 9 and 10, Rocky Linux 9 and Alpine: a new kernel, a restart, and no reason left afterwards; a stale service; the connection cut in the middle of an update.

## 8. Steps

1. `pending` and `apply`.
2. `restart_reasons`, `stale` and `restart`.
3. The course, the manual, and an example with a schedule of `sidera serve`.

All in one release of the library. The engine needs no change.

## 9. Approved

1. A module of the library, with functions and one course, and no new operation in the core.
2. Nothing is removed unless the course names it.
3. An update goes on when the run is cancelled or loses its connection, as stopping it halfway is worse.
4. The module decides itself whether a restart is needed, with one set of rules for all systems.
5. `restart` also restarts stale services, unless told not to.

# Sidera — the lab of virtual machines

Status: built (`test/lab`). It completes the container lab of `make lab`, which stays the quick check.

## 1. Goals

- Run every core operation against whole machines: a real init, a real package manager, a real restart. Containers cannot show `system.reboot`, units that survive it, kernel parameters, mounts or a firewall.
- Cover the families the operations claim to support.
- Be prepared by sidera itself, so that the lab is also its first user.
- In the end, replace the lab scripts of ligo, veho and similar projects by courses (section 5).

Not goals: load and soak runs (plan M10).

## 2. The machines

LXD virtual machines, with the images of Ubuntu and of `images.lxd.canonical.com`, and for Rocky Linux 10 its own cloud image, which `rocky10.sh` checks and prepares once (`sidera-newer-systems.md` §2):

| Name | System | Init | Packages | Escalation |
| --- | --- | --- | --- | --- |
| `ubuntu` | Ubuntu 24.04 | systemd | apt | sudo |
| `debian` | Debian 12 | systemd | apt | sudo |
| `alma` | AlmaLinux 9 | systemd | dnf | sudo |
| `alpine` | Alpine 3.23 | OpenRC | apk | doas |
| `suse` | openSUSE 16.0 | systemd | zypper | sudo |
| `arch` | Arch Linux | systemd | pacman | sudo |
| `rocky` | Rocky Linux 9 | systemd | dnf | sudo |
| `ubuntu26` | Ubuntu 26.04 | systemd | apt | sudo (sudo-rs) |
| `rocky10` | Rocky Linux 10 | systemd | dnf | sudo |

`alma`, `rocky` and `rocky10` run SELinux in enforcing mode, as their installers leave it; the images of the first two come without it, so `prepare.star` installs the policy and restarts them once to label the files. `TestMachines` then checks that files keep their labels.

Each has 2 virtual CPUs, 1 GiB of memory, a disk of 5 GiB (12 GiB for `rocky10`, whose image is larger) and a fixed address in 10.247.0.0/24. `lab.env` holds the settings, and the git-ignored `lab.local.env` overrides them.

The pool uses LXD's `dir` driver, which needs no privileges and no block device but stores each disk and each snapshot in full. So only the machines of `LAB_SNAPSHOTS` have one, by default `ubuntu` and `rocky`, which the CIS courses need clean each time. These two also have an empty second disk of 6 GiB (`LAB_DATA_DISKS`). That makes 74 GiB in all. The preflight asks for that much, and disks are trimmed after each start. Set `LAB_STORAGE_SOURCE` to a directory on a disk with room. On a host with a ZFS pool, `LAB_STORAGE_DRIVER=zfs` with `LAB_STORAGE_SOURCE` naming a dataset (such as `data/sidera-lab`) makes LXD create the dataset and remove it with the pool; disks and snapshots are then copy-on-write.

## 3. How it works

`test/lab/lab.sh up` checks the host and makes the lab's SSH key; then courses do the rest, run by the `sidera` on the `PATH` (v0.2.0 or later) with the LXD plugin of `sidera.lock` (0.1.0 or later). `lab.star` makes the LXD objects and the machines of `machines.star` with cloud-init (`user-data.yaml`: user `deploy`, the lab's key), and waits for cloud-init and `sshd`; it sets `user.sidera.become` and `user.sidera.groups` on each machine. The fleet is the LXD plugin's (`fleet: [plugin:lxd]` in `sidera.yaml`): it lists the machines with the host keys it reads through LXD's agent, so that SSH accepts only those, with no `known_hosts`. `prepare.star` prepares the machines, `baseline.star` saves the snapshots, named `baseline`, and `lab.star` starts them again. `reset [NAME...]` runs `reset.star`, which restores the snapshots, removes the data disks and the machines without a snapshot, then `up`. `down` runs `down.star -p destroy=sidera-lab` after the prompt. `test` resets and runs `TestMachines` of `internal/lab`, on the fleet the plugin lists, with an empty `known_hosts`: the same suite as the container lab, and a real restart. `make lab-vms` is `lab.sh test`.

The design is that of the labs of ligo, veho and lxd-spiffe: the fallback for a broken snap wrapper, the tag on LXD objects, the preflight, the snapshots.

## 4. Threat notes

| Threat | Mitigation |
| --- | --- |
| `down` removes something that is not the lab's | Every object carries `user.sidera-lab=yes`; the LXD plugin changes and removes only those, and `down.star` runs only with `-p destroy=` the name of the project, after the prompt |
| A machine in the middle answers for a lab machine | The LXD plugin reads the host keys through LXD's agent, not over the network, and SSH accepts only those |
| The private key of the lab leaks | Made by `up`, mode 0600, in the git-ignored `.state`; it opens the lab machines only |
| The lab fills the disk of the host | The preflight counts every disk and snapshot; disks are trimmed |

## 5. Towards labs written as courses

The LXD objects and the machines are courses since the LXD plugin (backlog B-17), `host_key` and `local.write`: the plugin checks the tag of section 4, the host keys are read through the agent, and the confirmation of `down` is a required parameter. `lab.sh` keeps what a course does not do: the preflight, the SSH key, `status`, `ssh`, `stop` and `test`. Next: the labs of ligo and veho.

## 6. The BSD machines

`test/lab/bsd/lab.sh` runs FreeBSD, OpenBSD and NetBSD (`sidera-bsd.md` §5) in an LXD project, a pool and a network of their own, so that either lab can be reset while the other is in use. `make lab-bsd` runs `TestMachines` on them.

- **Images:** `image.py` downloads the official image of each system, checks it against the checksum kept in the script, and starts it in QEMU. It drives the serial console until the system takes the lab's SSH key; `files/prepare.sh` then adds the user `deploy`, `doas` and the service `lab`. This happens once, in about five minutes, and needs QEMU and `genisoimage`. The images stay in `.state`.
- **Host keys:** LXD has no agent on a BSD. `image.py` records the host key while it prepares the image, over a port of the control machine only, and `lab.sh` writes it in the fleet. Every machine made from an image has its key.
- **Start:** LXD's legacy BIOS (`security.csm`). NetBSD did not come up with LXD's UEFI.
- **Reset:** a machine is removed and made again from its image.
- **Checks:** `down` and `up` touch only objects tagged `user.sidera-bsd=yes`.

## 7. Runs cut short

`test/lab/resume/resume.py` checks `course resume` (`sidera-durability.md` §7) on real hosts, for hours if asked. It applies `main.star` with a PostgreSQL of its own in a container, cuts each run short up to five times at random moments, and resumes it until it ends:

- `SIGKILL`, `SIGINT` or `SIGTERM` to sidera;
- PostgreSQL restarted, killed, or not answering for a few seconds or for longer than sidera waits.

The commands of the course are not idempotent: each adds a line to a journal on its host. After a run, no line may be missing, and a line may be there twice only if `resume` had reported that command as in flight. No temporary directory may be left, and a lease only by a run that was killed after its end was recorded.

```
test/lab/resume/resume.py --sidera dist/sidera --fleet test/lab/bsd/.state/fleet.star --identity test/lab/bsd/.state/id_ed25519 --hours 8
```

`--state` and `--fault` take a database of the operator and the command that harms it, such as a Patroni cluster and a switch of its leader. Each run is a line of JSON in `--out`, with its seed; the tool stops after three bad runs (`--stop`) and keeps their logbook. It removes from the hosts what it reported as left behind, so that each fault counts once.

Results on FreeBSD, OpenBSD and NetBSD, 2026-12-27:

| Database | Runs | Cut short | Bad |
| --- | --- | --- | --- |
| PostgreSQL in a container, restarted, killed or frozen | 52 | 65 times | 0 |
| Patroni cluster of three VMs, 23 changes of leader (Patroni restarted or stopped on the leader, or its VM killed), with the password by name | 34 | 42 times | 0 |
| The container again, four hours and a half, sidera 0.14.0 | 2536 | 1396 times | 7: a directory of `file.tempdir` left behind |
| The same with 0.15.0, every cut in the first 0.3 seconds (`--seconds 0.3 --database 0`) | 19 | 92 times | 0 |
| The container again, four hours, sidera 0.15.0 | 2030 | 1163 times | 0 |

No command was lost, and none was repeated that `resume` had not reported as in flight. The directories were left by a cut between the making of one and the record of its name; `sidera-durability.md` §4.5 is the answer. The aimed cuts found the second fault, half a lease that kept later runs off the host (core engine §10). In the last row, 14 more runs did not count: OpenBSD reset the SSH connection of the tool itself.

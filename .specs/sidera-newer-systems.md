# Ubuntu 26.04 and Enterprise Linux 10: the labs and the CIS modules

Status: **built** (approved 2026-12-29). Backlog B-61. Extends [sidera-lab.md](sidera-lab.md) and [sidera-module-platforms.md](sidera-module-platforms.md).

## 1. Why

The labs stop at Ubuntu 24.04, Debian 12 and Enterprise Linux 9. What is newer differs where sidera touches it:

- Ubuntu 26.04 has the coreutils written in Rust (`rust-coreutils` 0.10) behind `ls`, `stat` and the others, and `sudo-rs` 0.2. The scripts of sidera have never run on them. Its OpenSSH is 10.2, with ML-KEM.
- AlmaLinux 10 and Rocky Linux 10 have OpenSSH 9.9, with ML-KEM, and need a processor of the level x86-64-v3.

CIS has published benchmarks v1.0.0 for Ubuntu 26.04, Rocky Linux 10 and AlmaLinux 10. ComplianceAsCode 0.1.83 has a profile that scores Red Hat Enterprise Linux 10, after its benchmark v1.0.1. The one for Ubuntu 26.04 is in its development branch only, with DRAFT in its title; the next release, 0.1.84, is due at the end of February 2027.

## 2. The labs

The older releases stay: they are supported for years, and they are where a fallback is tested, such as the classical key exchange.

1. `make lab` gets two more containers, Ubuntu 26.04 and AlmaLinux 10. This part goes with the post-quantum work (`sidera-post-quantum.md`), which needs them.
2. `make lab-vms` gets two more machines: `ubuntu26` and `rocky10`.
3. The lab of the module library moves one machine of each cluster to the newer release, so that the clusters are tested with both: `db1` and `bao2` to Ubuntu 26.04, `el3` and `bao4` to Enterprise Linux 10. Two machines for the CIS modules are made when they are needed.

LXD's image server has no virtual machine of Enterprise Linux 10. The lab takes the cloud image of the distribution itself: a fixed version, with its SHA-256 in the repository, imported into the local LXD once. These images have no LXD agent. A script, `test/lab/rocky10.sh`, starts the image once without a network, installs the agent from the disk LXD gives it, and publishes the result as the image `sidera-rocky10`. Machines made from it are like all the others.

If something of sidera fails on the Rust tools, it is fixed in sidera, with a test. If the fault is in the tool, the manual names the version.

## 3. The CIS modules

`cis/ubuntu-26.04` and `cis/rocky-10`, sisters of the two that exist: the same functions, parameters and audit, and the server profile at level 1 or 2.

- Each begins as a copy of its older sister, and follows the differences that the new profile shows.
- The scripts that are the same in all four modules go to `cis/scripts/`, once. Today they are copied between two. The rules stay apart, one product each.
- `cis/rocky-10` is measured on Rocky Linux 10. AlmaLinux 10 is refused by its check of the system, as version 9 of it is today by `cis/rocky-9`: CIS has another document for it.
- The audit of `cis/ubuntu-26.04` takes the rules as a file of the project, a parameter, since no release has them. A script in the module builds that file in a container, from one commit of ComplianceAsCode. Once 0.1.84 is out, the audit downloads it, as the one of 24.04 does.
- The README says what scores the module: the profile, its version or commit, and that the one of Ubuntu 26.04 is a draft. The numbers are checked against the profile. The documents of CIS were not read: they are for personal use, and their text is not copied.

**Done** means what it meant for the older two: every rule that applies passes at level 1 and at level 2, a second run changes nothing, and `simulate` before the first run fails nowhere. A rule of a draft profile that is wrong itself is named in the README, and not worked around.

## 4. Threat model

| Threat | Mitigation | What remains |
| --- | --- | --- |
| A forged cloud image | HTTPS, and a SHA-256 in the repository, taken from a file of checksums whose signature was checked once by hand | The distribution itself |
| Hardening locks people out of a host | As in the older modules: the login is tried again before the old way in goes, a syntax check before each file of `sshd` and `sudo`, and advice to try a copy first | `sudo-rs` reads fewer settings than `sudo`: a rule that it does not know must fail in the check, before the file is in place |
| A draft profile gives false confidence | The README says that it is a draft | A later profile may ask for more |

## 5. Order and releases

1. The containers, with the post-quantum work, in sidera 0.20.0.
2. The machines of `make lab-vms`, and the fixes they ask for, also in 0.20.0 if they are small.
3. The two CIS modules and the library's lab, in the library's 0.13.0.

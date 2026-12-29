# Post-quantum cryptography in sidera and its plugins

Status: **built** (approved 2026-12-29). Backlog B-60. Completes sections 9, 10 and 11 of [sidera-core-engine.md](sidera-core-engine.md).

Who records traffic today can decrypt it once a large quantum computer exists, if its keys were agreed on with a classical exchange alone. sidera carries passwords and private keys, so this matters now. Signatures are less urgent: one is forged only while a connection is made.

## 1. What there is today

Measured on 2026-12-28 with the released 0.19.1, or read in the code where it says so.

| Connection | Key exchange | Keys that sign |
| --- | --- | --- |
| SSH to OpenSSH 9.9 or newer | `mlkem768x25519-sha256`, post-quantum (measured with 10.0 and 10.6) | Ed25519, or `ssh-mldsa44-ed25519` for the host and for the login (measured with 10.6), if the fleet pins the `host_key` |
| SSH to Enterprise Linux 9 (OpenSSH 9.9) | Classical: its system-wide policy leaves ML-KEM out, until the module `PQ` is added to it (found in the lab, 2026-12-29) | As above |
| SSH to OpenSSH 8.5 to 9.8 | Classical: their one post-quantum exchange, `sntrup761x25519-sha512`, is not in Go's library | Classical |
| TLS of sidera (HTTP operations, PostgreSQL, the pages of `serve`) and of the plugins `lxd`, `vault` and `openstack` | `X25519MLKEM768` whenever the other side has it: the default of Go, which nothing in our code or in the dependencies changes (read) | Classical: public authorities issue nothing else |
| Files of the plugin `sops` | Those of age: post-quantum for a recipient `age1pq1...`, which the plugin opens (in its manual) | None |
| Records of runs in PostgreSQL | None: AES-GCM with a key of the user | None |

The faults:

1. `diffie-hellman-group14-sha1`, which Go's library calls insecure, is still offered, last.
2. Nobody is told which exchange a connection got, and nobody can insist on a post-quantum one.
3. A host whose key in `known_hosts` is an ML-DSA one is not recognised by it: `plainAlgorithms` in `internal/remote/auth.go` does not have the type.
4. `local.ssh_key` makes Ed25519 keys only.
5. No test says that TLS stays post-quantum. One line that sets `CurvePreferences` would undo it without a word.

## 2. The change in sidera

1. **Exchanges.** sidera offers what Go's library offers by default, in its order, without those in `ssh.InsecureAlgorithms()`. An exchange that the library adds later comes with the update.
2. **A setting**, `ssh.post_quantum` in `sidera.yaml`:
   - `prefer`, the default: post-quantum where the host has it, else classical.
   - `require`: only post-quantum exchanges are offered, to every host and every jump host. A host without one is refused before the login, so that no password is sent. The error names the host, says that OpenSSH has such an exchange from 9.9 on unless the system turns it off, and names the setting. It is permanent: it is not tried again.
3. **An event**, `host.connect`, for each connection that sidera opens: the host, the key exchange, the type of the host key, and whether the exchange is post-quantum. `sidera logbook show` names the hosts of a run that got a classical one. It is no warning: with `prefer` it is an expected state.
4. **`known_hosts`** may hold keys of type `ssh-mldsa44-ed25519`, `ssh-mldsa-44`, `ssh-mldsa-65` and `ssh-mldsa-87`. For a host that nobody knows yet they come last, so that `--accept-new-hostkeys` goes on recording keys that older SSH clients can read.
5. **`local.ssh_key`** takes `type`: `ed25519`, the default, or `mldsa44-ed25519`, which signs with both. A file with a key of the other type is refused and never replaced, as a key may be in use.

The post-quantum exchanges are a list of ours, of names: the library does not mark them. A test compares it with the exchanges that the library supports, and fails when a new one is in neither list.

## 3. The change in the plugins

Plugins never open SSH (section 9 of the core spec), so section 2 covers them. In their own connections nothing is missing; what they get is a proof that stays:

- `vault`, `lxd` (over HTTPS) and `openstack`: a test against a TLS server that accepts `X25519MLKEM768` only. It fails if a later change or a dependency takes the group away.
- `sops`: a test that opens a file for a recipient `age1pq1...`, unless there is one.
- One paragraph in each manual: what is post-quantum, and what the other side needs for it.

The same test goes into sidera for the HTTP operations, the connection to PostgreSQL and the pages of `serve`. The plugins change nothing that a user sees, so they need no release of their own.

## 4. What stays out

- **`sntrup761x25519-sha512`.** Go's library lets nobody add an exchange, and a copy of it is some 13,000 lines to keep up with security fixes. The Go project has it proposed, with the code written (golang/go#84267). When it lands, an update of the dependency brings it, and section 2.1 offers it without a change; the list of names gets it now.
- **TLS that requires post-quantum.** Many servers do not have it yet. It can follow the setting of SSH later.
- **Post-quantum certificates**, of TLS and of SSH. No public authority issues the first; for the second there is no finished specification.
- **Git.** The `git` of the machine fetches modules, with its own TLS and SSH.
- **Types of ML-DSA keys other than the pair with Ed25519** in `local.ssh_key`: alone, they lose the classical half that protects if ML-DSA is broken.

## 5. Threat model

| Threat | Mitigation | What remains |
| --- | --- | --- |
| Traffic recorded today is decrypted later | A post-quantum exchange first; `require` for who must be sure | With `prefer`, hosts with OpenSSH before 9.9, and those of Enterprise Linux 9. The event names them |
| Someone between sidera and the host removes the post-quantum exchange from the offer | SSH signs the whole negotiation with the host key, so the login fails; `require` leaves nothing to fall back to | Someone who can forge the signature of a classical host key, which needs the quantum computer at that very moment |
| ML-KEM turns out to be broken | Every exchange that we take joins it with X25519 | None beyond today |
| A key of a new type locks people out | `ed25519` stays the default, and an existing key is never replaced | A person who chooses `mldsa44-ed25519` for hosts with an older OpenSSH. The documentation of the argument says so |
| The event tells an attacker which hosts are weak | The logbook is readable by its owner only, and in `serve` by those who may see the run, as now; the exchange is visible on the wire anyway | None |

## 6. Tests, first

- Unit, against SSH servers in the test process: each exchange is negotiated in the order wanted; SHA-1 is not offered; `require` refuses a classical server, before a password is asked for, also through a jump host; the event has the right values; an ML-DSA key in `known_hosts` is recognised, and another one is refused.
- `local.ssh_key` with both types: made, kept, refused when it is of the other type, and nothing written by `simulate`.
- `make lab`, with the targets it has: Debian 12 (OpenSSH 9.2) is reached with `prefer` and refused with `require`, and so is AlmaLinux 9 with its own policy; Ubuntu 26.04, AlmaLinux 10 and Alpine are reached with both; on Alpine also with an ML-DSA host key and login key. `make lab-bsd` on the three BSDs, to see that the shorter offer still reaches them.
- The TLS tests of section 3, in sidera and in each plugin.

The documentation goes with it: the settings of `ssh`, the event, `local.ssh_key`, and a page of the threat model that has the table of section 1.

It is a minor release of sidera: servers that have only SHA-1 exchanges can no longer be reached.

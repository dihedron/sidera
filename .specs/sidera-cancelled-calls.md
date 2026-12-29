# A cancelled call leaves no temporary file

Status: **built** (approved 2026-12-28). Backlog B-43. Completes section 10 of [sidera-core-engine.md](sidera-core-engine.md): nothing is left behind on a target.

## 1. The fault

When a call is cancelled, or passes its deadline, sidera sends `TERM` to the script over SSH, and closes the connection five seconds later if nothing answers. Scripts that write a file make `.sr.XXXXXXXXXX` next to it, and remove it in a trap on `EXIT`. In `dash` and in BusyBox `ash`, which are `sh` on Debian, Ubuntu and Alpine, a shell that a signal ends does not run that trap. The file stays, next to the real one, and may hold part of a secret. Its mode is `0600`.

`sr_write_atomic` in `srlib.sh`, which `Put`, `hostname` and `service` use, has no trap at all.

Measured on 2026-12-28, with `TERM` sent to a script that waits for its input:

| Shell | Trap on `EXIT` only | With a trap on the signal too |
| --- | --- | --- |
| `dash`, BusyBox `ash` | the file stays | removed |
| `bash`, `ksh93` | removed | removed |
| `mksh` | removed, when the input ends | removed, when the input ends |

## 2. The change

1. `srlib.sh` begins with `trap 'exit 129' HUP; trap 'exit 130' INT; trap 'exit 143' TERM`. A signal is then an ordinary exit, and the trap on `EXIT` runs. It is one place, for every script of today and tomorrow.
2. `sr_write_atomic` runs in a subshell with its own trap on `EXIT`, so it never replaces a trap of its caller.
3. The scripts that must go on to their end keep ignoring the signals, as they do now: those of the lease, and `file_tree`, which must not hand back half a tree.

A shell runs a trap only when the command in front of it ends. OpenSSH sends the signal to the whole group of processes, so that command ends too; for one that ignores it, the connection is closed after five seconds, as today.

What `mksh` does is safe: the script goes on when its input ends, but the checksum of what arrived is wrong, and the file is not replaced.

## 3. What remains

- `KILL`, a crash or a power cut: no script can clean up after them. The names start with `.sr.`, and the manual says that such a file older than the run can be deleted. sidera does not search for them: it would have to look into directories that the course did not name.
- With `sudo`, the signal of `sshd` cannot reach a process of root. Then the input ends, the checksum is wrong, and the script removes the file itself.
- The instant between `mktemp` making the file and the script knowing its name.

## 4. Threat model

| Threat | Mitigation | What remains |
| --- | --- | --- |
| Part of a secret stays on the target after a cancelled call | The change above | Section 3; the file is readable by its owner only |
| A script stops halfway where it did not before | The default of the signals was to stop at once; now the script stops after its clean-up. Scripts that ignore signals set that after the library is loaded, so theirs wins | |

## 5. Tests, first

- For each shell that the tests find, as `TestLeaseCutShort` does: a script that gets `TERM` while it reads, for `file_write`, `file_download`, `file_unpack` and `put`. Nothing with `.sr.` is left, and the old file is as it was. These fail on Debian today.
- In `make lab`: a write of a large file that is cancelled halfway, over a real `sshd`, as the login user and through `sudo`, on Debian, AlmaLinux and Alpine; in `make lab-bsd` the same.

One pull request; the change needs no choice in the language or in the protocol.

# Safer changes: validated files, CRLF scripts, homes of removed users

- **Status:** Implemented, approved on 2026-12-27
- **Backlog:** B-19, B-28, B-29
- **Spec sections:** core engine §6 (operations), §10 (remote execution), §13 (preflight)

## 1. `validate`: judge a file before it replaces the old one

A bad `sudoers` or `sshd_config` can lock everybody out of a host.

```python
file.content(h, path = "/etc/sudoers.d/deploy", data = rules, mode = "0440",
             validate = ["visudo", "-cf", "{}"], _become = True)
```

- It is an argument of `file.content`, `file.copy`, `file.line`, `file.block` and `file.replace`.
- It is a list: a program and its arguments, run without a shell. Exactly one argument contains `{}`, which stands for the path of the new file; anything else is an error before the run touches a host.
- It runs on the host after the new file has its content, mode and owner, in the directory of the old one, and before it takes its place. It runs as the user the operation runs as.
- A status other than 0 fails the operation with the kind `invalid_content`, with the last 4 KiB of what the program printed. The old file stays, and the new one is removed.
- When the content does not change, the program does not run. A change of mode or owner alone does not run it either.
- A program that is not on the host is `missing_tool`, and nothing changes.
- `course simulate` cannot run it, as the new content is not on the host. The diff says `validated on apply by: visudo -cf {}`.
- With `secret_data`, or a `file.line` that carries a secret, the error gives the status only: a program that complains may quote the line.

With `validate`, `file.copy` takes files of at most 16 MiB, as `file.content` does; without it, it has no limit. The program must leave the new file as it is: one that changes it fails the operation too.

The program sees one file alone. The manual says what this does not cover: `nginx -t` or `named-checkconf` on a file that is only a part of a configuration, and programs that want a certain file name, such as `systemd-analyze verify`.

## 2. Scripts with CRLF line endings

A Windows checkout gives scripts CRLF line endings, on which `sh` fails with errors that do not name the cause.

- `cmd.sh`, `cmd.query` and `cmd.ensure` turn CRLF at the end of a line into LF, in a file given with `src`. A carriage return elsewhere stays.
- `course preflight` warns, naming the file and the `.gitattributes` line that prevents it (`*.sh text eol=lf`).
- The hash in the events of the run is the one of the script as sent.
- A script written in the course and the files of `file.copy` are not touched.

## 3. Removing a user's home on BusyBox

`user.user(state = "absent", remove_home = True)` calls `deluser --remove-home` where there is no `userdel`. BusyBox's removal follows a directory that its owner swaps for a symbolic link at the right moment, so a user can have root delete something else. `file.absent` closes this: it takes the tree over before it removes it.

- The user is removed first, without the home, then the home goes the way of `file.absent`.
- The home is left, with a warning in the diff, when it is not a directory, is a mount point, does not belong to the user, or is `/` or a directory directly below it, such as `/var`.
- `userdel -r` and `pw userdel -r` stay as they are.

The race was shown by a test on Alpine: under it, `deluser --remove-home` left the home half removed, and reported nothing. A home below a directory that another account can change is refused before the user is removed, as in `file.absent`.

## 4. Threat model

| Threat | Mitigation |
| --- | --- |
| The new file is read by others while it is validated | It has its final mode and owner before the program starts, and is made with mode 0600 |
| Someone swaps the new file between validation and its place | Its directory is checked before the write, as today: only its owner and root can write there |
| The path of the new file is read as an option or by a shell | It is absolute, and no shell is involved |
| The program hangs | The operation's deadline applies |
| The program prints a secret | See section 1 |

## 5. Tests

- `validate`: accepts, refuses, missing program, no `{}`, two `{}`, unchanged content, secret content, all five operations, dash and BusyBox ash.
- A lab case with `visudo` and `sshd -t` on every distribution and BSD: a broken file is refused and SSH and sudo still work.
- CRLF: ends of lines only, the last line without an end, a lone CR, the hash. A fuzz target: the result has no CRLF, and a file without one is unchanged.
- The home: a process that swaps directories for links while the user is removed.

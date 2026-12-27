# cmd.run

Runs a command, without a shell.

The command gets its arguments as they are: no wildcards, no variables, no pipes. For those use cmd.sh. It always counts as a change and does not run in a simulation, since sidera cannot know what a command does; where a question is enough use cmd.query, and to have it run only when needed cmd.ensure.

The module declares the command in TOOLS, unless it is one of the base set.

Fails:
  With exit_code when the command ends with a code that is not in ok_codes; the error has the end of what it said. What the command did until then stays.

Example:
  cmd.run(h, argv = ["systemctl", "daemon-reload"], _become = True)

# cmd.sh

Runs a shell script.

The script stops at the first command that fails (set -e) and at the first variable that is not set (set -u), and can call the functions of srlib (sr_have, sr_sha256, sr_write_atomic...). Give a script of one line as script, and a longer one as src, a file of the project: it is sent over the connection and never written on the host. A secret goes in secret_env, not in args, which every account of the host can see.

It always counts as a change and does not run in a simulation. To have a script run only when it is needed use cmd.ensure.

Fails:
  With invalid_argument unless exactly one of script and src is given. With exit_code when the script ends with a code that is not in ok_codes, or with the kind that the script gives to sr_fail. What the script did until then stays.

Example:
  cmd.sh(h, src = "shop/import.sh", args = ["/srv/shop"], secret_env = {"TOKEN": secret("env:SHOP_TOKEN")}, _become = True)

# cmd.query

Runs a shell script that only looks.

It is like cmd.sh, but never counts as a change and runs in a simulation too, so that what comes after it can decide on real answers. That the script changes nothing is the word of its author: sidera does not check it.

A code that is an answer and not a failure, such as the 1 of grep, belongs in ok_codes; the output has the code.

Fails:
  With invalid_argument unless exactly one of script and src is given. With exit_code when the script ends with a code that is not in ok_codes.

Example:
  busy = cmd.query(h, script = "grep -q ' /srv ' /proc/mounts", ok_codes = [0, 1]).out.exit_code == 0

# cmd.ensure

Runs a shell script if another one says it is needed.

First runs the check: with 0 there is nothing to do, and with any other code the change is due. Then it runs the script, and the check again, which must now succeed. So a second run changes nothing, and a script that did not do its work is found out. In a simulation only the check runs.

The two scripts are check and script, for one line each, or one file of the project, src, that defines the functions check and apply. Both get the same arguments and variables. That the check only looks is the word of its author.

Fails:
  With invalid_argument unless there are check and script, or src alone with both functions. With exit_code when the script fails, or when the check still fails after it; what the script did stays.

Example:
  cmd.ensure(h, check = "test -e /srv/shop/.ready", script = "/srv/shop/bin/init", _become = True)

# cmd.raw

Runs a command line as it is, for a host without a working sh.

The line goes to the login shell of the account, whatever that is: no srlib, no _become, no feature tests. It is for the first step on a machine that lacks what the other operations need, such as installing a shell, and for network equipment. Quoting is up to the course: do not build the line from data that you do not trust.

It always counts as a change and does not run in a simulation.

Fails:
  With exit_code when the line ends with a code that is not in ok_codes.

Example:
  cmd.raw(h, line = "show version")

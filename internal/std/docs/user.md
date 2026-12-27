# user.user

Makes sure that a local user exists as described, or does not exist.

What is not given stays as it is; for a new user, the host chooses it. The groups must exist: user.group makes them. With groups, the user is in those and in no others, unless append is set; without groups, the memberships are not touched. The home directory is made for a new user only, and stays when the user is removed, unless remove_home is set.

password_hash is what /etc/shadow holds, never the password itself. It goes to the host on standard input, where no other account can see it, and never appears in the diff. "*" or "!" lets nobody in with a password.

It needs root to change anything. On Alpine, changing a user that exists needs the package shadow.

Fails:
  With invalid_argument for a name or a value that /etc/passwd cannot hold. With permission without root, with precondition when a group does not exist, and with missing_tool when the host lacks the command for the change. Everything is checked before the first change, but a command that fails leaves the changes before it.

Example:
  user.user(h, name = "shop", system = True, shell = "/usr/sbin/nologin", home = "/srv/shop", create_home = False, _become = True)

# user.group

Makes sure that a local group exists as described, or does not exist.

Without gid the host chooses the number of a new group, and that of an existing one stays. The members of a group belong to user.user. Changing the number does not change the files that have the old one. It needs root to change anything.

Fails:
  With permission without root, and with missing_tool when the host lacks the command for the change (on Alpine, the number of a group that exists needs the package shadow). With error when the host refuses, as for a group that is the primary one of a user.

Example:
  user.group(h, name = "shop", system = True, _become = True)

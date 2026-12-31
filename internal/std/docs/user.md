# user.user

Makes sure that a local user exists as described, or does not exist.

What is not given stays as it is; for a new user, the host chooses it. An empty comment removes the one that is there. The groups must exist: user.group makes them. With groups, the user is in those and in no others, unless append is set; without groups, the memberships are not touched. The home directory is made for a new user only, and stays when the user is removed, unless remove_home is set.

password_hash is what /etc/shadow holds, never the password itself. It goes to the host on standard input, where no other account can see it, and never appears in the diff. "*" or "!" lets nobody in with a password. Without it a new user has no password either, and can sign in with an SSH key. On Alpine, whose sshd does without PAM, "!" keeps the keys out as well, so a new user gets "*" there.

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

# user.authorized_keys

Lets SSH keys in as a user, or takes them out.

Each of the keys is a line as authorized_keys has it: options such as from="10.0.0.0/8" if wanted, the type, the key, and a comment. Two lines are about the same key when type and key are the same, so other options or another comment change its line and add no second one. Lines about other keys, and comments, stay as they are, unless exclusive is set: then these are the only keys. The diff shows the type, the fingerprint, the comment and the options of each key that comes or goes.

The file is ~/.ssh/authorized_keys. It gets the mode 0600 and its directory 0700, and the directory is made if it is missing. As root, everything there is done with the rights of the user, who could otherwise lead root to another file with a link. The home directory must exist: user.user makes it.

Where the AuthorizedKeysFile of sshd names another file, give it as path. That file is written as file.content does, by the account of the call, in a directory that no other account can change. A new one has the mode 0644, as sshd reads it with the rights of the user.

Fails:
  With invalid_argument for a line that is no public key, for a private key, whose text is never repeated, and for exclusive with an empty list, which would let nobody in. With precondition when there is no such user or home directory, or when ~/.ssh or the file is a symbolic link. With permission when neither root nor the user calls it, and with concurrent_modification when somebody changed the file in the meantime.

Example:
  user.authorized_keys(h, user = "deploy", keys = ["ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIKqLbvQkZuS1EDFrdUPm7ZWnfTAlkAyOwXAc6CI0eGWz ci"], exclusive = True, _become = True)

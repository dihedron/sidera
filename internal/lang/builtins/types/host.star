"""A host, of the fleet or made with host()."""

# string: the name or IP address that sidera connects to.
address = None

# string: "sudo", "doas" or "": how _become changes user.
become = None

# tuple: the names of its groups.
groups = None

# string: the name of the host that sidera goes through; "" if there is none.
jump = None

# string: the name.
name = None

# int: the port of SSH.
port = None

# bool: whether the course made it with host(), and it is not in the fleet.
runtime = None

# string: how sidera reaches it: "ssh".
transport = None

# string: who logs in; "" if the fleet does not say.
user = None

# dict: its variables, with those of its groups. They cannot change.
vars = None

def as_user(name):
    """Gives the same host, whose operations run as a user.

    It saves _become on each call; a call may still say otherwise. A module that
    is given such a host works as that user too.

    Args:
      name (string): the user, such as "root".

    Returns:
      host: the host, equal to this one in everything else.

    Example:
      harden(h.as_user("root"))
    """

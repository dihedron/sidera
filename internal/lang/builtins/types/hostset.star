"""A set of hosts, in the order of the fleet.

len(), for, in and an index work on it. a | b has the hosts of both, a & b those
in each, and a - b those of a that are not in b.
"""

def as_user(name):
    """Gives the same hosts, whose operations run as a user.

    Args:
      name (string): the user, such as "root".

    Returns:
      hostset: the hosts.

    Example:
      parallel(ctx.fleet.all().as_user("root"), harden)
    """

def filter(fn):
    """Gives the hosts that a function chooses.

    Args:
      fn (function): takes a host, and returns whether to keep it.

    Returns:
      hostset: the hosts, in the same order.

    Example:
      primaries = db.filter(lambda h: h.vars.get("role") == "primary")
    """

def names():
    """Gives the names of the hosts.

    Returns:
      list[string]: the names, in the order of the set.

    Example:
      log.info("to do: " + ", ".join(web.names()))
    """

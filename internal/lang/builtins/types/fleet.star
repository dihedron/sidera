"""The hosts of the run, ctx.fleet, narrowed by --limit."""

# tuple: the names of the groups.
groups = None

# string: the expression of --limit; "" if there is none.
limit = None

def all():
    """Gives every host.

    Returns:
      hostset: the hosts, in the order of the fleet.

    Example:
      parallel(ctx.fleet.all(), harden)
    """

def group(name):
    """Gives the hosts of a group.

    A group without hosts gives an empty set and a warning.

    Args:
      name (string): the group.

    Returns:
      hostset: its hosts, in the order of the fleet.

    Fails:
      When the fleet has no such group.

    Example:
      web = ctx.fleet.group("web")
    """

def host(name):
    """Gives one host.

    Args:
      name (string): its name.

    Returns:
      host: the host.

    Fails:
      When the fleet has no such host, or --limit leaves it out.

    Example:
      primary = ctx.fleet.host("db-01")
    """

def select(expr):
    """Gives the hosts that an expression selects.

    The terms are group:NAME, host:GLOB and var:NAME with ==, !=, in or exists;
    and, or, not and parentheses combine them. A selection of nothing gives an
    empty set and a warning.

    Args:
      expr (string): the expression.

    Returns:
      hostset: the hosts, in the order of the fleet.

    Fails:
      When the expression is malformed.

    Example:
      ctx.fleet.select("group:web and not host:web-02")
    """

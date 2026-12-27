"""What parallel() and serial() return: an outcome for each host.

res[h] is the outcome of the host h. len(), for and in work on the hosts.
"""

# bool: whether every host succeeded.
all_ok = None

# bool: whether changed() has any host.
any_changed = None

def changed():
    """Gives the hosts where something changed.

    It looks at the result of an operation that the body returned: a body that
    returns anything else counts as not changed.

    Returns:
      hostset: the hosts that succeeded with a result that says changed.

    Example:
      serial(res.changed(), restart, batch = 1)
    """

def failed():
    """Gives the hosts that failed.

    Hosts that were stopped or never started are not among them, nor in ok().

    Returns:
      hostset: the hosts.

    Example:
      for h in res.failed():
          log.warn(res[h].error.message, host = h.name)
    """

def items():
    """Gives each host with its outcome.

    Returns:
      list[tuple]: pairs of a host and an outcome, in the order of the hosts.

    Example:
      rows = [[h.name, o.ok] for h, o in res.items()]
    """

def ok():
    """Gives the hosts that succeeded.

    Use it for a next step that must leave out the others.

    Returns:
      hostset: the hosts.

    Example:
      parallel(res.ok(), configure)
    """

def values():
    """Gives what the body returned on the hosts that succeeded.

    Returns:
      list[any]: the values, in the order of the hosts.

    Example:
      versions = parallel(web, version).values()
    """

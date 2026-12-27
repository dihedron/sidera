"""Moves a service from one host to another.

Start with move(), which leaves the service running on one host only.
"""

load("@op//service", "service")

def move(old, new, name):
    """Stops a service on a host, and starts it on another.

    The service is down in between. It is not started again at boot on the
    old host.

    Args:
      old (host): where the service runs now.
      new (host): where it has to run. The service is installed there
        already, with its configuration.
      name (string): the name of the service, without ".service".

    Returns:
      bool: whether anything had to change.

    Fails:
      When the service does not stop; nothing is changed. When it does not
      start on the new host; it is then stopped on both.

    Example:
      move(ctx.fleet.host("web1"), ctx.fleet.host("web2"), "shop")
    """
    # First here: two copies at once would write to the same storage.
    stopped = service.service(old, name = name, state = "stopped", enabled = False)
    started = service.service(new, name = name, state = "started", enabled = True)
    return stopped.changed or started.changed

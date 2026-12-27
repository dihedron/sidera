"""Keeps a service on hosts.

Start with deploy().
"""

load("@op//h", "h")
load("//lib/other.star", "look")
load("//lib/missing.star", "gone")

REQUIRES = requires(sidera = "[0.1.0,)")

PARAMS = params(
    size = param.int(default = 3, doc = "how many"),
    kind = param.string(enum = ["a", "b"], doc = "which one"),
    names = param.list(of = "string", default = [], doc = "the names"),
)

# The port that the service
# listens on.
PORT = 80

_private = 1

def deploy(hosts, name, *rest, force = "a, b", mode = {"x": [1, 2]}, **more):
    """Puts the service on the hosts.

    What it does, in: order.

    Args:
      hosts (list[host]): where it goes; a text that
        goes on.
      name (string): its name.
      *rest (any): more names.
      force (optional[string]): what to force.
      mode (map[string, list[int]]): the mode.
      **more (Setting): the others.

    Returns:
      dict: from each host
      to its state.

    Fails:
      When it cannot.

      Or when it does not want to.

    Example:
      if True:
          deploy([], "x")
    """
    def inner():
        return 1
    h.run(hosts[0], name = name)
    return {"n": inner(), "m": _seen(hosts[0])}

def quiet(x):
    """Does nothing that lasts.

    Args:
      x (host): the host.
    """
    look(x)
    gone(x)
    return None

def _seen(x):
    """Reads something."""
    return h.query(x)

def main(ctx):
    """Applies it.

    Returns:
      dict: what deploy() gives.
    """
    return deploy(ctx.hosts, "x")

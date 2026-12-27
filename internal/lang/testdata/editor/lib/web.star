"""Serves pages.

It is for the tests of the editor.
"""

load("@op//t", _t = "t")

# The operations, for the modules that load this one.
t = _t

# The port of https.
PORT = 443

def deploy(hosts, site, port = PORT):
    """Puts a site on hosts.

    The hosts keep what they have <else>.

    Args:
      hosts (list[host]): where to put it.
      site (string): its name.
      port (int): where it listens.

    Returns:
      list[host]: the hosts that changed.

    Fails:
      When there is no such site.

    Example:
      deploy(hosts, "shop", port = 8443)
    """
    return [h for h in hosts if t.on(h, name = site).changed]

def _hidden():
    """Is of this module only."""

"""Serves sites."""

load("@op//file", "file")

# The port of https.
PORT = 443

def deploy(h, site, port = PORT, key = None):
    """Puts a site on a host.

    See <script>alert(1)</script> and [here](command:x).

    Args:
      h (host): where to put it.
      site (string): its name.
      port (int): where it listens.
      key (optional[secret]): its key.

    Returns:
      bool: whether the host changed.

    Fails:
      When there is no such site.

    Example:
      deploy(h, "shop", port = 8443)
    """
    return file.content(h, path = "/srv/" + site, data = str(port), sensitive = key != None).changed

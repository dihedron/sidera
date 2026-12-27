"""The names that a fleet file has, and no others: it loads nothing."""

def group(name, vars = {}, jump = "", password = None, become_password = None, ssh_key = None):
    """Declares a group of hosts.

    What it says holds for each host in it; a host may say otherwise for itself.
    When two groups of a host disagree and the host says nothing, the fleet is
    refused.

    Args:
      name (string): the name, for ctx.fleet.group() and "group:NAME".
      vars (map[string, any]): variables of all its hosts.
      jump (string): the name of the host to go through.
      password (optional[secret]): the password to log in with, as secret().
      become_password (optional[secret]): the password that sudo asks for, as
        secret().
      ssh_key (optional[secret]): the private key to log in with, as secret(),
        instead of the keys of whoever runs sidera. It is read when sidera first
        connects, so the course may make it before.

    Example:
      group("web", vars = {"http_port": 80}, jump = "bastion")
    """

def host(name, address = "", port = 22, user = "", become = "", groups = [], vars = {}, host_key = None, jump = "", password = None, become_password = None, ssh_key = None):
    """Declares a host.

    Args:
      name (string): the name, for ctx.fleet.host(), "host:NAME" and messages.
      address (string): the name or IP address to connect to; the name of the
        host if it is empty.
      port (int): the port of SSH.
      user (string): who logs in; if empty, ssh.user of sidera.yaml, or else
        the user who runs sidera.
      become (string): "sudo" or "doas", for operations with _become.
      groups (list[string]): the groups it is in, each declared with group().
      vars (map[string, any]): its variables, for h.vars. They override those of
        its groups.
      host_key (optional[string]): its public keys, one on a line as in a .pub
        file. Only these are accepted then.
      jump (string): the name of the host to go through.
      password (optional[secret]): the password to log in with, as secret().
      become_password (optional[secret]): the password that sudo asks for, as
        secret().
      ssh_key (optional[secret]): the private key to log in with, as secret(),
        instead of the keys of whoever runs sidera. It is read when sidera first
        connects, so the course may make it before.

    Example:
      host("web-01", address = "192.0.2.11", user = "deploy", become = "sudo", groups = ["web"])
    """

def secret(ref):
    """Refers to a secret, which is read only when it is needed.

    Args:
      ref (string): where the secret is, such as "env:SUDO_PASSWORD".

    Returns:
      secret: the reference.

    Example:
      group("dmz", become_password = secret("env:SUDO_PASSWORD"))
    """

def struct(**fields):
    """Makes a value with fields.

    Args:
      **fields (any): the fields, read as s.name.

    Returns:
      struct: the value.

    Example:
      site = struct(user = "deploy", zone = "example.com")
    """

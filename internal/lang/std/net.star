"""Addresses and networks, of IPv4 and IPv6.

  load("@std//net.star", "netmask", net_host = "host")

A network is written "10.0.0.0/24" or "fd00::/64". The address of a host with
its prefix, "10.0.0.5/24", stands for the network it is in. With a value that is
not known yet, in a simulation, the answer is not known either.
"""

def contains(net, address):
    """Tells whether an address is in a network.

    Args:
      net (string): the network.
      address (string): the address, without a prefix.

    Returns:
      bool: whether it is. An address of the other family is not.

    Fails:
      When net is not a network or address not an address.

    Example:
      contains("10.0.0.0/24", "10.0.0.5")   # True
    """
    return _net.contains(net, address)

def host(net, n):
    """Gives an address of a network by its number.

    Load it under another name, as host is a builtin.

    Args:
      net (string): the network.
      n (int): the number: 0 is the address of the network itself, 1 the first
        after it, and -1 the last, which in IPv4 is the one for broadcasts.

    Returns:
      string: the address, without a prefix.

    Fails:
      When net is not a network, or has no address with this number.

    Example:
      net_host("10.0.0.0/24", 1)   # "10.0.0.1"
    """
    return _net.host(net, n)

def netmask(net):
    """Gives the mask of a network, for the files that want one.

    Args:
      net (string): the network.

    Returns:
      string: the mask, "255.255.255.0" for a /24.

    Fails:
      When net is not a network.

    Example:
      netmask("10.0.0.5/24")   # "255.255.255.0"
    """
    return _net.netmask(net)

def prefix(net):
    """Gives the length of the prefix of a network.

    Args:
      net (string): the network.

    Returns:
      int: the length, 24 for a /24.

    Fails:
      When net is not a network.

    Example:
      prefix("10.0.0.5/24")   # 24
    """
    return _net.prefix(net)

def is_ipv4(text):
    """Tells whether a text is an address of IPv4.

    Args:
      text (string): the text.

    Returns:
      bool: whether it is one, without a prefix.

    Example:
      is_ipv4("10.0.0.5")   # True
    """
    return _net.is_ipv4(text)

def is_ipv6(text):
    """Tells whether a text is an address of IPv6.

    Args:
      text (string): the text.

    Returns:
      bool: whether it is one, without a prefix and without brackets.

    Example:
      is_ipv6("fd00::5")   # True
    """
    return _net.is_ipv6(text)

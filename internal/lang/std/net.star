"""Addresses and networks: load("@std//net.star", net_host = "host").

A network is written "10.0.0.0/24" or "fd00::/64". The address of a host with
its prefix, "10.0.0.5/24", stands for the network it is in.
"""

def contains(net, address):
    """Returns whether address is in net."""
    return _net.contains(net, address)

def host(net, n):
    """Returns the n-th address of net: 0 is the network's own, -1 the last."""
    return _net.host(net, n)

def netmask(net):
    """Returns the mask of net, "255.255.255.0" for a /24."""
    return _net.netmask(net)

def prefix(net):
    """Returns the length of the prefix of net, 24 for a /24."""
    return _net.prefix(net)

def is_ipv4(text):
    """Returns whether text is an IPv4 address, with no prefix."""
    return _net.is_ipv4(text)

def is_ipv6(text):
    """Returns whether text is an IPv6 address, with no prefix."""
    return _net.is_ipv6(text)

"""Helpers for dicts.

  load("@std//dicts.star", "merge", "pick")
"""

def merge(*dicts):
    """Makes one dict out of many.

    The dicts given do not change. It is one level deep: a dict inside a later
    one replaces the one with the same key, and does not mix with it.

    Args:
      *dicts (dict): the dicts. Where two have the same key, the later one wins.

    Returns:
      dict: a new dict with the entries of all.

    Example:
      merge({"port": 80, "tls": False}, {"tls": True})   # port 80, tls True
    """
    out = {}
    for d in dicts:
        out.update(d)
    return out

def pick(d, keys):
    """Takes some entries of a dict.

    Args:
      d (dict): the dict, which does not change.
      keys (list[string]): the keys to take. One that d has not is left out.

    Returns:
      dict: a new dict with those entries only, in the order of keys.

    Example:
      pick({"port": 80, "tls": True}, ["port", "user"])   # {"port": 80}
    """
    return {k: d[k] for k in keys if k in d}

"""Versions as software reports them.

  load("@std//version.star", "at_least")

"1.36.0", "v3.5.1", "8.9p1" and "2.0.0-rc.1" are versions. Numbers compare as
numbers, and a missing one is 0. A word that announces a release, such as rc,
comes before it; any other word comes after it, and before the next number:
8.9rc1, 8.9, 8.9p1, 8.9.1. What follows a "+" does not count.

The versions of packages have rules of their own: ask the package manager of the
host.
"""

# The words that announce a release, from the farthest to the nearest.
_BEFORE = ["dev", "snapshot", "alpha", "beta", "pre", "preview", "rc"]

# What stands for a part that is missing, and for a zero, so that 1.2 is 1.2.0.
_END = (1, 0, "")

def _parts(v):
    """Cuts a version into parts that compare as tuples.

    A tuple begins with its rank: 0 for a word that announces a release, 1 for
    the end, 2 for any other word and 3 for a number.
    """
    if len(v) > 256 or not re.match("[vV]?[0-9]", v):
        fail("version: %r is not a version, such as 1.36.0: take it out of the text with re.search" % v[:64])
    out = []
    for m in re.find_all("[0-9]+|[a-z]+", v.lower().removeprefix("v").partition("+")[0]):
        t = m.text
        if t.isdigit():
            out.append((3, int(t), "") if int(t) else _END)
        elif t in _BEFORE:
            out.append((0, _BEFORE.index(t), ""))
        else:
            out.append((2, 0, t))
    return out

def compare(a, b):
    """Compares two versions.

    Args:
      a (string): a version, 256 characters at most.
      b (string): another one.

    Returns:
      int: -1 when a is older than b, 0 when they are the same, 1 when a is
        newer. Unknown, in a simulation, when one of them is.

    Fails:
      When one is not a version: it must begin with a number, or with "v" and a
      number.

    Example:
      compare("8.9p1", "8.10")   # -1
    """
    for v in (a, b):
        if not is_known(v):
            return v
    x, y = _parts(a), _parts(b)
    for i in range(max(len(x), len(y))):
        p = x[i] if i < len(x) else _END
        q = y[i] if i < len(y) else _END
        if p != q:
            return -1 if p < q else 1
    return 0

def at_least(a, b):
    """Tells whether a version is another one or newer.

    Args:
      a (string): the version there is.
      b (string): the oldest that will do.

    Returns:
      bool: whether a is b or newer. Unknown, in a simulation, when one of them
        is.

    Fails:
      When one is not a version, as compare().

    Example:
      if not at_least(found, "1.36.0"):
          fail("version %s is too old" % found)
    """
    for v in (a, b):
        if not is_known(v):
            return v
    return compare(a, b) >= 0

"""Versions that software reports: load("@std//version.star", "at_least").

"1.36.0", "v3.5.1", "8.9p1" and "2.0.0-rc.1" are versions. Numbers compare as
numbers, and a missing one is 0. A word that announces a release, such as rc,
comes before it; any other word comes after it, and before the next number:
8.9rc1, 8.9, 8.9p1, 8.9.1. What follows a "+" does not count. The versions of packages have rules of their own: ask the
package manager of the host.
"""

_BEFORE = ["dev", "snapshot", "alpha", "beta", "pre", "preview", "rc"]

_END = (1, 0, "")  # or a zero

def _parts(v):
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
    """Returns -1 when a is older than b, 0 when they are the same, 1 when it is newer."""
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
    """Returns whether a is b or newer."""
    for v in (a, b):
        if not is_known(v):
            return v
    return compare(a, b) >= 0

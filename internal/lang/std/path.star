"""Paths on the hosts, as text: nothing here looks at a host.

  load("@std//path.star", "dirname", path_join = "join")

With a path that is not known yet, in a simulation, the answer is not known
either.
"""

def join(*parts):
    """Joins the parts of a path with "/".

    Load it under another name, as join is a builtin.

    Args:
      *parts (path): the parts. An absolute one drops those before it, and empty
        ones are left out.

    Returns:
      path: the path; "" without parts.

    Example:
      path_join("/etc", "app", "app.conf")   # "/etc/app/app.conf"
    """
    out = ""
    for p in parts:
        if not is_known(p):
            return p
        if p.startswith("/") or not out:
            out = p
        elif p:
            out = out + p if out.endswith("/") else out + "/" + p
    return out

def dirname(path):
    """Gives the directory of a path, as the command dirname.

    Args:
      path (path): the path. Slashes at its end do not count.

    Returns:
      path: all but the last part; "." when there is only one, and "/" for "/".

    Example:
      dirname("/etc/app/app.conf")   # "/etc/app"
    """
    if not is_known(path):
        return path
    p = path.rstrip("/")
    if not p:
        return "/" if path else "."
    if "/" not in p:
        return "."
    return p.rpartition("/")[0].rstrip("/") or "/"

def basename(path):
    """Gives the last part of a path, as the command basename.

    Args:
      path (path): the path. Slashes at its end do not count.

    Returns:
      string: the last part; "/" for "/", and "" for an empty path.

    Example:
      basename("/etc/app/app.conf")   # "app.conf"
    """
    if not is_known(path):
        return path
    p = path.rstrip("/")
    if not p:
        return "/" if path else ""
    return p.rpartition("/")[2]

def is_absolute(path):
    """Tells whether a path starts at the root.

    Args:
      path (path): the path.

    Returns:
      bool: whether it begins with "/".

    Example:
      is_absolute("app/app.conf")   # False
    """
    if not is_known(path):
        return path
    return path.startswith("/")

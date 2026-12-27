"""Paths of targets, "/" between their parts: load("@std//path.star", path_join = "join")."""

def join(*parts):
    """Joins parts with "/". An absolute part drops those before it; empty ones are left out."""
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
    """Returns the directory of path, as dirname(1): "." when it names none."""
    if not is_known(path):
        return path
    p = path.rstrip("/")
    if not p:
        return "/" if path else "."
    if "/" not in p:
        return "."
    return p.rpartition("/")[0].rstrip("/") or "/"

def basename(path):
    """Returns the last part of path, as basename(1): slashes at the end do not count."""
    if not is_known(path):
        return path
    p = path.rstrip("/")
    if not p:
        return "/" if path else ""
    return p.rpartition("/")[2]

def is_absolute(path):
    """Returns whether path starts from "/"."""
    if not is_known(path):
        return path
    return path.startswith("/")

PARAMS = params(
    size = param.int(default = 3),
    **{}
)

PORT = 80

def none(a):
    return a

def _none():
    pass

def shape(a, b, c, d = 1, *, e):
    """no full stop
    and no empty line

    Args:
      a: no type
      b (strin): wrong type
      c (list[string): not closed
      d (int):
      d (int):
      x (int): is not there

    Notes:
      Not a section.
    Returns:
      nothing that has a type
    stray text
    Fails:
    Args:
      a (int): again
    Example:
      shape(
    """
    return a

def silent(a):
    """Says it all."""
    return a

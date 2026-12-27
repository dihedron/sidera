"""Text for people to read."""

def table(rows, header = None, align = None):
    r"""Writes rows as columns that line up.

    There are two spaces between columns. A wide character, such as a Chinese
    one, counts as two.

    Args:
      rows (list[list[any]]): the rows, all of the same length. A cell shows as
        str() writes it, and None as nothing.
      header (optional[list[string]]): the names of the columns, with a rule
        below them.
      align (optional[list[string]]): "left" or "right" for each column; left
        for all if it is left out.

    Returns:
      string: the lines, for log.info().

    Fails:
      When a cell has a line break, a tab or a secret, or when the rows are not
      of the same length.

    Example:
      log.info("versions\n" + format.table([["db1", 16], ["db2", 17]], header = ["host", "version"], align = ["left", "right"]))
    """

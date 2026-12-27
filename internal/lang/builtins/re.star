r"""Regular expressions.

They are those of Go (RE2): there are no backreferences and no lookaround, and
no expression can take forever. Flags go in the expression: (?i) ignores case,
with (?m) ^ and $ match at each line, and with (?s) a dot matches a line break.

Write an expression as a raw text, r"\d+". It has 4096 bytes at most, and a
text 16 MiB. A secret is refused, as a match would give part of it away.
"""

def escape(text):
    """Writes a text as an expression that matches just that text.

    Args:
      text (string): the text, given by position.

    Returns:
      string: the expression.

    Example:
      re.search("^" + re.escape(name) + "=", text)
    """

def find_all(pattern, text, n = -1):
    r"""Finds all the matches, from left to right.

    Args:
      pattern (string): the expression.
      text (string): where to look.
      n (int): how many matches at most; -1 for all.

    Returns:
      list[match]: the matches; an empty list if there is none.

    Fails:
      When pattern is not an expression.

    Example:
      ports = [int(m.groups[0]) for m in re.find_all(r":(\d+)\s", out)]
    """

def match(pattern, text):
    """Matches an expression at the beginning of a text.

    The match may end anywhere: put $ at the end of the expression to match the
    whole text.

    Args:
      pattern (string): the expression.
      text (string): where to look.

    Returns:
      optional[match]: the match, or None.

    Fails:
      When pattern is not an expression.

    Example:
      if not re.match(r"[a-z][a-z0-9-]*$", name):
          fail("%s is not a name" % name)
    """

def search(pattern, text):
    r"""Finds the first match, anywhere in a text.

    Args:
      pattern (string): the expression.
      text (string): where to look.

    Returns:
      optional[match]: the match, or None.

    Fails:
      When pattern is not an expression.

    Example:
      m = re.search(r"version (\d+\.\d+)", out)
      version = m.groups[0] if m else ""
    """

def split(pattern, text, n = -1):
    r"""Cuts a text at each match.

    Args:
      pattern (string): the expression that matches what is between the pieces.
      text (string): what to cut.
      n (int): how many pieces at most, the last with all the rest; -1 for all.

    Returns:
      list[string]: the pieces, without what matched.

    Fails:
      When pattern is not an expression.

    Example:
      fields = re.split(r"\s+", line)
    """

def sub(pattern, repl, text, n = -1):
    r"""Replaces the matches in a text.

    Args:
      pattern (string): the expression.
      repl (string): what comes in place of a match. $1, ${1} and ${name} are
        the groups, and $$ is a dollar.
      text (string): the text.
      n (int): how many matches to replace, from the left; -1 for all.

    Returns:
      string: the new text.

    Fails:
      When pattern is not an expression, or the result is too large.

    Example:
      re.sub(r"port = \d+", "port = 8080", conf)
    """

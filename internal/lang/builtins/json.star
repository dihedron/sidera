"""JSON, from and to the values of a course."""

def decode(x, default = None):
    """Reads JSON into a value.

    Objects become dicts, arrays lists, and null None. A number is an int, or a
    float if it has a fraction or an exponent.

    Args:
      x (string): the text. It is given by position.
      default (any): what to return for a text that is not JSON. If it is left
        out, such a text is an error.

    Returns:
      any: the value.

    Fails:
      When x is not JSON and there is no default.

    Example:
      state = json.decode(cmd.query(h, script = "cat /var/lib/app/state.json").out.stdout)
    """

def encode(x):
    """Writes a value as JSON, on one line.

    A struct or a record becomes an object. The keys of a dict are sorted, so
    the same value always gives the same text.

    Args:
      x (any): the value. It is given by position.

    Returns:
      string: the text.

    Fails:
      When x holds something that JSON has not, such as a secret, a function or
      a key that is not a string.

    Example:
      json.encode({"name": "web", "port": 80})
    """

def encode_indent(x, prefix = "", indent = "\t"):
    r"""Writes a value as JSON, on many lines.

    Args:
      x (any): the value. It is given by position.
      prefix (string): what each line but the first begins with.
      indent (string): what each level adds.

    Returns:
      string: the text, without a line break at the end.

    Fails:
      As encode().

    Example:
      file.content(h, path = "/etc/app.json", data = json.encode_indent(conf, indent = "  ") + "\n", _become = True)
    """

def indent(str, prefix = "", indent = "\t"):
    """Writes a text that is JSON already again, on many lines.

    Args:
      str (string): the JSON. It is given by position.
      prefix (string): what each line but the first begins with.
      indent (string): what each level adds.

    Returns:
      string: the text.

    Fails:
      When str is not JSON.

    Example:
      log.info(json.indent(answer, indent = "  "))
    """

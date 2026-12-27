"""YAML, from and to the values of a course."""

def decode(text):
    """Reads YAML into a value.

    It takes the plain part of YAML: one document, with keys that are strings
    and come once. Anchors, aliases and tags are refused.

    Args:
      text (string): the YAML, 4 MiB at most. It is given by position.

    Returns:
      any: the value: dicts, lists and plain values; None for an empty text.

    Fails:
      When the text is not YAML, or has what is refused; the error has the line.

    Example:
      conf = yaml.decode(local.read(src = "files/app.yaml").out.content)
    """

def encode(value, indent = 2):
    """Writes a value as YAML.

    The keys are sorted, so the same value always gives the same text. A string
    that a reader could take for something else, such as "yes" or "08", is
    quoted.

    With a secret in the value, the result is a secret, for an argument such as
    secret_data.

    Args:
      value (any): the value.
      indent (int): the spaces of each level, 2 or 4.

    Returns:
      string: the text, which ends with a line break; a secret if value holds
        one.

    Example:
      conf = yaml.encode({"scope": "main", "password": secret("env:PG_PASSWORD")})
      file.content(h, path = "/etc/patroni/main.yml", secret_data = conf, mode = "0600", _become = True)
    """

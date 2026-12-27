"""The types of the parameters of a course, for params().

Each has a default, which makes the parameter optional, and a doc, which
sidera shows to who runs the course.
"""

def bool(default = None, doc = ""):
    """Declares a parameter that is true or false.

    On the command line: -p name=true.

    Args:
      default (optional[bool]): the value when none is given. Without it, the
        parameter must be given.
      doc (string): what the parameter is for.

    Returns:
      any: the declaration, for params() only.

    Example:
      PARAMS = params(force = param.bool(default = False, doc = "stop the node even if it is the leader"))
    """

def duration(default = None, doc = ""):
    """Declares a parameter that is a length of time.

    On the command line: -p name=90s, or 5m, or 1h30m. The course gets the
    text, which arguments such as timeout take.

    Args:
      default (optional[duration]): the value when none is given. Without it,
        the parameter must be given.
      doc (string): what the parameter is for.

    Returns:
      any: the declaration, for params() only.

    Example:
      PARAMS = params(wait = param.duration(default = "5m", doc = "how long to wait for a node"))
    """

def float(default = None, doc = ""):
    """Declares a parameter that is a number.

    On the command line: -p name=0.5.

    Args:
      default (optional[float]): the value when none is given. Without it, the
        parameter must be given.
      doc (string): what the parameter is for.

    Returns:
      any: the declaration, for params() only.

    Example:
      PARAMS = params(ratio = param.float(default = 0.25, doc = "the part of the memory for buffers"))
    """

def int(default = None, doc = ""):
    """Declares a parameter that is a whole number.

    On the command line: -p name=3.

    Args:
      default (optional[int]): the value when none is given. Without it, the
        parameter must be given.
      doc (string): what the parameter is for.

    Returns:
      any: the declaration, for params() only.

    Example:
      PARAMS = params(replicas = param.int(default = 2, doc = "web servers on each site"))
    """

def list(default = None, doc = "", of = "string"):
    """Declares a parameter that is a list.

    On the command line it is JSON: -p 'name=["a", "b"]'.

    Args:
      default (optional[list[any]]): the value when none is given. Without it,
        the parameter must be given.
      doc (string): what the parameter is for.
      of (string): the type of the elements, such as "int".

    Returns:
      any: the declaration, for params() only.

    Example:
      PARAMS = params(tags = param.list(of = "string", default = [], doc = "the tags of the machines"))
    """

def path(default = None, doc = ""):
    """Declares a parameter that is a path on the hosts.

    On the command line: -p name=/srv/data.

    Args:
      default (optional[path]): the value when none is given. Without it, the
        parameter must be given.
      doc (string): what the parameter is for.

    Returns:
      any: the declaration, for params() only.

    Example:
      PARAMS = params(data = param.path(default = "/var/lib/app", doc = "where the data is"))
    """

def secret(default = None, doc = ""):
    """Declares a parameter that is a secret.

    On the command line it is a reference, never the secret itself: -p
    name=env:API_TOKEN. The course gets a secret, as secret() makes.

    Args:
      default (optional[string]): the reference to use when none is given.
        Without it, the parameter must be given.
      doc (string): what the parameter is for.

    Returns:
      any: the declaration, for params() only.

    Example:
      PARAMS = params(token = param.secret(doc = "the token of the API"))
    """

def string(default = None, doc = "", enum = None):
    """Declares a parameter that is a text.

    On the command line: -p name=value.

    Args:
      default (optional[string]): the value when none is given. Without it, the
        parameter must be given.
      doc (string): what the parameter is for.
      enum (optional[list[string]]): the values it may have, of letters,
        digits, "_", "-" and ".".

    Returns:
      any: the declaration, for params() only.

    Example:
      PARAMS = params(env = param.string(enum = ["staging", "prod"], doc = "where to deploy"))
    """

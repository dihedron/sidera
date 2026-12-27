"""Greets people."""

REQUIRES = requires(sidera = "[0.1.0,)")

load("@op//local", "local")
load("//greet/words.star", "word")

TOOLS = tools(required = ["curl"], provides = provides(packages = ["p*"]))

PARAMS = params(size = param.int(default = 3, doc = "how many"))

# Whether to shout.
LOUD = False

def greet(who):
    """Greets somebody.

    Args:
      who (string): their name.

    Returns:
      string: the greeting.
    """
    return word + " " + who + ", " + local.read(src = "greet/files/tail.txt").out.content

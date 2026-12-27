"""Messages of a course.

They go to the output of the run and to its logbook, as events. A secret in a
field shows as <secret>. print() is the same as log.info().
"""

def debug(msg, style = None, **fields):
    """Writes a message for who looks for a fault.

    The human output leaves it out; the plain and json ones and the logbook have
    it.

    Args:
      msg (string): the message, given by position.
      style (enum{ok,warn,error,em}): how it looks: green, yellow, red or bold.
        It changes nothing else.
      **fields (any): values that go with the message, by name; level, msg and
        site are taken.

    Example:
      log.debug("the answer of the API", status = r.out.status)
    """

def info(msg, style = None, **fields):
    """Writes a message.

    A message may have several lines, such as a table.

    Args:
      msg (string): the message, given by position.
      style (enum{ok,warn,error,em}): how it looks: green, yellow, red or bold.
        It changes nothing else: an error in red fails nothing.
      **fields (any): values that go with the message, by name; level, msg and
        site are taken.

    Example:
      log.info("the cluster is up", style = "ok", members = 3)
    """

def warn(msg, style = None, **fields):
    """Writes a warning, for what the reader should look at and is no failure.

    Args:
      msg (string): the message, given by position.
      style (enum{ok,warn,error,em}): how it looks: green, yellow, red or bold.
      **fields (any): values that go with the message, by name; level, msg and
        site are taken.

    Example:
      log.warn("no backup is configured", host = h.name)
    """

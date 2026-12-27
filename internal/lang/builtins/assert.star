"""Checks, in test files only: each fails the test when it does not hold."""

def contains(container, item, msg = ""):
    """Checks that something is in a list, a dict or a text.

    Args:
      container (any): whatever "in" takes: a list, the keys of a dict, a text.
      item (any): what must be in it.
      msg (string): what to add to the error.

    Example:
      assert.contains(mock.calls("file.content")[0].args["data"], "listen 80")
    """

def eq(got, want, msg = ""):
    """Checks that two values are equal; the error shows both.

    Args:
      got (any): what the course gave.
      want (any): what it should be.
      msg (string): what to add to the error.

    Example:
      assert.eq(len(mock.calls("pkg.package")), 2)
    """

def fails(fn, match = ""):
    """Checks that a function fails.

    Args:
      fn (function): what to call, without arguments: use a lambda.
      match (string): a text that the error must have in it; it is not an
        expression.

    Example:
      assert.fails(lambda: deploy(ctx, []), "no hosts")
    """

def ne(got, want, msg = ""):
    """Checks that two values are not equal.

    Args:
      got (any): what the course gave.
      want (any): what it must not be.
      msg (string): what to add to the error.

    Example:
      assert.ne(first, second)
    """

def true(cond, msg = ""):
    """Checks that a condition holds.

    Args:
      cond (any): the condition; None, False, 0 and what is empty do not hold.
      msg (string): what to add to the error.

    Example:
      assert.true(res.all_ok, "a host failed")
    """

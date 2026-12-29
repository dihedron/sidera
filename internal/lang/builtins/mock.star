"""Answers in place of operations, in test files only.

In a test no operation runs. Each one that the course calls must have an answer
here, except local.read, which reads the file of the project, and approve(), to
which the answer is yes.
"""

def calls(name):
    """Lists the calls of an operation that the test made so far.

    Args:
      name (string): the operation, such as "pkg.package", given by position.

    Returns:
      list[call]: the calls, in the order they ended.

    Fails:
      When there is no such operation.

    Example:
      assert.eq([c.host for c in mock.calls("service.restart")], ["web1", "web2"])
    """

def op(name, returns = None, changed = False, diff = "", fails = None, message = "", answer = None):
    """Sets how an operation answers, until the test ends.

    A second call for the same operation takes the place of the first.

    Args:
      name (string): the operation, such as "pkg.package", or "approve".
      returns (dict): the fields of its output, checked against its schema.
        Those left out are empty: 0, "", False or an empty list.
      changed (bool): whether it says that it changed something.
      diff (string): what it says that it changed.
      fails (optional[string]): the kind of an error, such as "unreachable", to
        fail instead.
      message (string): the text of that error.
      answer (function): takes the call, and returns a dict with any of
        returns, changed, diff, fails and message, for an answer that depends
        on the host or on the arguments.

    Fails:
      When there is no such operation, or returns does not fit its schema.

    Example:
      mock.op("pkg.package", returns = {"version": "1.26.1"}, changed = True)
      mock.op("approve", fails = "approval_refused", message = "not today")
      mock.op("cmd.query", answer = lambda call: {"returns": {"stdout": call.host}})
    """

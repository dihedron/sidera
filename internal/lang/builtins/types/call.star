"""A call of an operation, as mock.calls() and answer see it."""

# dict: the arguments, with the defaults.
args = None

# string: the name of the endpoint; None if the operation takes none.
endpoint = None

# string: the name of the host; None if the operation takes none.
host = None

# dict: _become, the user or None, _name and _timeout.
options = None

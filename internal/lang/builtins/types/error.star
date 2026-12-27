"""An error as a value, in an outcome."""

# string: the name of the host it happened on; "" if there is none.
host = None

# string: what kind it is, to decide on: "fail" from fail(), "max_fail" from a fan-out, "timeout", "unreachable", "exit_code" and others from operations, and "error" for the rest.
kind = None

# string: what happened, for people.
message = None

# string: the operation that failed; "" if there is none.
op = None

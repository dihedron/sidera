"""What an operation returns when it succeeds."""

# bool: whether it changed something; in a simulation, whether it would.
changed = None

# string: what changed, if the operation says.
diff = None

# string: how long it took, such as "1.25s".
duration = None

# error: None: a call that fails returns no result.
error = None

# host: where it ran; None for an operation without a host.
host = None

# bool: True.
ok = None

# string: the name of the operation.
op = None

# any: the output, with the fields that the operation declares, such as r.out.stdout.
out = None

# bool: whether it did not run, because this is a simulation.
skipped = None

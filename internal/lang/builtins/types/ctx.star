"""The context of a run, which the function of a course or a test takes."""

# fleet: the hosts of the run.
fleet = None

# string: "apply", "check" in a simulation, or "test" in a test.
mode = None

# string: when the run started, in RFC 3339 and UTC. A run that is resumed keeps it.
now = None

# struct: the parameters of the course, by name, checked against PARAMS.
params = None

# string: the ID of the run, as the logbook has it.
run_id = None

"""A match of a regular expression."""

# int: where it ends in the text, in bytes: the place after the last one.
end = None

# list[string]: what the groups matched, the first at 0; None for one that took no part.
groups = None

# dict: what the groups with a name, (?P<name>...), matched.
named = None

# int: where it begins in the text, in bytes.
start = None

# string: what matched.
text = None

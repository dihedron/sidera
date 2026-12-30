"""The checks of the soak (.specs/sidera-serve-soak.md, section 5), without the
lab: they take what was read, and return the breaks that they find."""

import re


def ledger(lines, steps, again, parts, whole):
    """The lines "STEP WORKER TIME" that a run wrote on one target.

    again: the steps that a person had done again, and may be there twice.
    parts: how many times the run was started. whole: it succeeded.
    """
    out, seen, writers, last = [], [], [], -1
    for line in lines:
        m = re.fullmatch(r"(\d+) (\S+) (\d+)", line)
        if not m:
            out.append(f"a line that no step wrote: {line!r}")
            continue
        step, worker = int(m[1]), m[2]
        if not writers or writers[-1] != worker:
            writers.append(worker)
        if step in seen:
            if step not in again or seen.count(step) > again.count(step):
                out.append(f"step {step} done twice")
        elif step < last:
            out.append(f"step {step} after step {last}")
        elif step > last + 1:
            out.append(f"steps {last + 1} to {step - 1} lost")
        seen.append(step)
        last = max(last, step)
    if whole and last != steps - 1:
        out.append(f"succeeded, and its last step is {last} of {steps - 1}")
    if len(writers) > max(parts, 1):
        out.append(f"{len(writers)} turns of workers in {parts} parts: two had it at once")
    return out


def ensured(names, steps, whole):
    """The files that a run of "state" made on one target."""
    missing = sorted(set(range(steps)) - {int(n) for n in names})
    return [f"succeeded without steps {missing}"] if whole and missing else []


def events(rows):
    """Rows (part, seq, time) of one run: each part begins after the last one ended."""
    out, spans = [], {}
    for part, _, at in rows:
        low, high = spans.get(part, (at, at))
        spans[part] = (min(low, at), max(high, at))
    order = sorted(spans)
    for a, b in zip(order, order[1:]):
        if spans[a][1] > spans[b][0]:
            out.append(f"part {a} goes on until {spans[a][1]}, after part {b} began at {spans[b][0]}")
    return out


def shown(kinds, steps, hosts):
    """kinds: how many events of each kind has a run that succeeded, in one part.
    Every step ran a command on every host, its script is there once at least,
    and so is the request that the course made."""
    out = []
    if kinds.get("exec", 0) < steps * hosts:
        out.append(f"{kinds.get('exec', 0)} commands are shown, of {steps * hosts}")
    out += [f"no event {k!r}" for k in ("script", "request") if not kinds.get(k)]
    return out


def audit(entries, runs, accepted, unsure, denied, unsure_denied):
    """entries: how many (result) of requests for runs the audit log has.
    runs: the IDs in the database. accepted: those that the driver was given.
    unsure: requests without an answer, which may have been taken or not."""
    out = []
    lost = sorted(set(accepted) - set(runs))
    if lost:
        out.append(f"accepted runs that are gone: {lost}")
    if entries.get("ok", 0) != len(runs):
        out.append(f"{len(runs)} runs, and {entries.get('ok', 0)} entries of the audit log")
    if not len(accepted) <= len(runs) <= len(accepted) + unsure:
        out.append(f"{len(runs)} runs, of {len(accepted)} accepted and {unsure} without an answer")
    if not denied <= entries.get("denied", 0) <= denied + unsure_denied:
        out.append(f"{denied} refused requests, and {entries.get('denied', 0)} entries")
    return out


def once(runs, asked):
    """runs: (id, name) in the database. asked: the name of each run that a
    program asked for, once or more with one key -> the IDs that it was given."""
    out, have = [], {}
    for i, name in runs:
        have.setdefault(name, []).append(i)
    for name, ids in sorted(have.items()):
        if len(ids) > 1:
            out.append(f"{name} was asked for once, and is there as the runs {ids}")
    for name, given in sorted(asked.items()):
        if set(given) != set(have.get(name, [])):
            out.append(f"{name} was given the runs {given}, and is there as {have.get(name, [])}")
    return out


def came(entries, runs, start, end, limit=600):
    """What the audit log has of schedules that come each minute, from start to
    end. entries: (schedule, time, whether it started a run). runs: how many
    there are of schedules. A minute comes once, and each one has an entry,
    but for those that pass while no worker reaches the database."""
    out, times = [], {}
    for name, at, _ in entries:
        times.setdefault(name, []).append(at)
    for name, all_ in sorted(times.items()):
        all_.sort()
        for a, b in zip(all_, all_[1:]):
            if int(a // 60) == int(b // 60):
                out.append(f"{name} came twice in the minute of {a:.0f}")
        for a, b in zip([start, *all_], [*all_, end]):
            if b - a > limit:
                out.append(f"{name} did not come for {b - a:.0f} s after {a:.0f}")
    if not times:
        out.append("no schedule came")
    started = sum(ran for _, _, ran in entries)
    if started != runs:
        out.append(f"{runs} runs of schedules, and {started} entries of the audit log")
    return out


def told(ended, notices, held, before, got, now, late=300):
    """Whether people were told of every run that ended, once.

    ended: (voyage, event) -> how many runs ended so. notices: (ID, voyage,
    event, how many it speaks of besides, state, time of the next try) of all
    messages about them. held: (voyage, event) -> how many wait for the next
    message to speak of them. before: what missing() gave when the soak began.
    got: the IDs that the receiver took."""
    out = [f"{n} runs more ended than were told of: {key}" for key, n in sorted(missing(ended, notices, held).items()) if n != before.get(key, 0)]
    for i, voyage, event, _, state, next_at in notices:
        if state == "given up":
            out.append(f"the message {i} was given up")
        elif state == "sent" and i not in got:
            out.append(f"the message {i} was never taken, and is there as sent")
        elif state == "due" and now - next_at > late:
            out.append(f"the message {i} is due since {now - next_at:.0f} s")
    return out


def missing(ended, notices, held):
    """(voyage, event) -> how many runs more ended than were told of."""
    out = dict(ended)
    for _, voyage, event, more, _, _ in notices:
        out[voyage, event] = out.get((voyage, event), 0) - 1 - more
    for key, n in held.items():
        out[key] = out.get(key, 0) - n
    return out


def taking(message, began, others, slack=10):
    """Whether a run that began at a time failed as another one was taking the
    lease of a host in that moment. others: (began, last sign of life) of the
    runs with one of its hosts; None for one that has not begun."""
    return "another controller is taking the lease" in message and any(
        b is not None and b - slack <= began <= at + slack for b, at in others)


def streamed(seen, there):
    """The IDs of the events that a stream gave, and of all that there are."""
    if seen == there:
        return []
    return [f"{len(seen)} events in the stream, {len(there)} in the database: missing {sorted(set(there) - set(seen))[:5]}, "
            f"twice {sorted({s for s in seen if seen.count(s) > 1})[:5]}"]


def stuck(runs, now, limit=600):
    """runs: (id, state, time of the last progress) of those that go on."""
    return [f"run {i} is {s} without progress for {int(now - at)} s" for i, s, at in runs if now - at > limit]


def answers(failures, windows, slack=120):
    """failures: (time, what) of requests that failed. windows: (start, end) of
    the faults that may cause them; an end of None is a fault that goes on."""
    return [f"{what} at {at:.0f}" for at, what in failures
            if not any(a <= at and (b is None or at <= b + slack) for a, b in windows)]


def secrets(text, values):
    """The names of the values that are in a text."""
    return [f"the value of {name} is in the text" for name, value in values.items() if value and value in text]


# What is measured of a process, and the growth that is never a leak: kB of
# memory, open files, connections to the database.
FLOORS = {"memory": 20000, "files": 20, "connections": 5}


def leak(samples, warm=3600, limit=0.2, floor=0):
    """samples: (time, value) of one process. The mean of the last quarter is
    compared with that of the quarter after the warm-up."""
    if not samples or samples[-1][0] - samples[0][0] < 2 * warm:
        return []
    start = samples[0][0] + warm
    rest = [v for t, v in samples if t >= start]
    n = max(len(rest) // 4, 1)
    a, b = sum(rest[:n]) / n, sum(rest[-n:]) / n
    return [f"grew from {a:.0f} to {b:.0f}"] if b > a * (1 + limit) and b - a > floor else []

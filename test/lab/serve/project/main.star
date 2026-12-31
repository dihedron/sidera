"""The courses of the soak of the server (.specs/sidera-serve-soak.md, 3)."""

load("@op//cmd", "cmd")
load("@op//http", "http")

REQUIRES = requires(sidera = "[0.18.0,)")
TOOLS = tools(optional = ["sleep"])
REVISION = 0

PARAMS = params(
    name = param.string(doc = "the name of the run, and of its files on the targets"),
    first = param.int(default = 0, doc = "the first of the two targets that follow each other"),
    steps = param.int(default = 30),
    pace = param.int(default = 1, doc = "seconds of a step"),
    detach = param.bool(default = False, doc = "whether a step goes on without its connection, and a resumed run finds it"),
)

def pair(ctx):
    hosts = sorted(ctx.fleet.all(), key = lambda h: h.name)
    n = ctx.params.first
    return hostset([hosts[n % len(hosts)], hosts[(n + 1) % len(hosts)]])

def ask():
    """Asks the server itself for something, which the page of the run then shows.

    No answer is no failure: the faults hit the server too."""
    attempt(http.get, url = "https://10.242.0.20/healthz", ca = "ca.pem", _timeout = "10s")

def ledger(ctx):
    """Appends the number of each step to a file: the proof of what was done, and by whom."""
    ask()
    p = ctx.params
    parallel(pair(ctx), lambda h: [append(h, p, i) for i in range(p.steps)])

def append(h, p, i):
    cmd.sh(h, src = "append.sh", args = [p.name, str(i), str(p.pace)], detach = p.detach)

def state(ctx):
    """Ensures a file for each step, so that no person is needed after a crash."""
    ask()
    p = ctx.params
    parallel(pair(ctx), lambda h: [ensure(h, p, i) for i in range(p.steps)])

def ensure(h, p, i):
    cmd.ensure(h, src = "ensure.sh", args = [p.name, str(i), str(p.pace)])

def broken(ctx):
    """Fails, as it must."""
    cmd.sh(list(pair(ctx))[0], script = "echo this course fails on purpose >&2; exit 7")

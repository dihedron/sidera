"""The course that resume.py cuts short and resumes. Its commands are not
idempotent: each adds a line to a journal on the host, so that a command that
was lost or repeated shows."""

load("@op//cmd", "cmd")
load("@op//file", "file")

REQUIRES = requires(sidera = "[0.1.0,)")
TOOLS = tools(required = ["sleep", "tr"])

PARAMS = params(steps = param.int(default = 6), journal = param.string(default = "/tmp/sidera-resume"))

def note(h, journal, what):
    cmd.sh(h, script = 'printf "%s\\n" "$1" >> "$2"; sleep 0.1', args = [what, journal])

def main(ctx):
    p = ctx.params

    def one(h):
        tmp = file.tempdir(h).out.path
        for i in range(p.steps):
            note(h, p.journal, str(i))
            file.content(h, path = tmp + "/last", data = str(i))
        failed = attempt(lambda: cmd.sh(h, script = "exit 3")).error.kind
        return [failed, cmd.sh(h, script = 'cat "$1/last"', args = [tmp]).out.stdout]

    hosts = ctx.fleet.all()
    aside = spawn(lambda: [note(h, p.journal + "-aside", "a") for h in hosts] and "aside")
    first = parallel(hosts, one).values()
    serial(hosts, lambda h: note(h, p.journal, "s"), batch = 1)
    return [first, join([aside])[0], str(ctx.now)]

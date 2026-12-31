load("@op//cmd", "cmd")
load("@op//conn", "conn")
load("@op//disk", "disk")
load("@op//facts", "facts")
load("@op//file", "file")
load("@op//http", "http")
load("@op//local", "local")
load("@op//pkg", "pkg")
load("@op//service", "service")
load("@op//system", "system")
load("@op//user", "user")
TOOLS = tools(optional = ["head", "sleep", "touch", "no-such-tool"], provides = provides(packages = ["*"]))
W = "WORK"
def kind(f, *args, **kw):
    return attempt(f, *args, **kw).error.kind
def main(ctx):
    h = host("a")
    return [EXPRS]

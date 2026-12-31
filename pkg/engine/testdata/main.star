"""Greets somebody.

It does so as many times as one asks for.
"""

load("@op//http", "http")
load("@op//local", "local")

REQUIRES = requires(sidera = "[0.1.0,)")
TOOLS = tools(required = ["jq"], optional = ["ss"], provides = provides(packages = ["nginx*"]))
PARAMS = params(who = param.string(doc = "whom to greet"), times = param.int(default = 2))

def main(ctx):
    names = [h.name for h in ctx.fleet.all()]
    for i in range(ctx.params.times):
        print(ctx.params.who, i, names)
    return "%s %d" % (ctx.params.who, ctx.params.times)

def broken(ctx):
    fail("on purpose")

def calls(ctx):
    local.read(src = "main.star")
    local.read(src = "w0.star")
    return "read twice"

def tells(ctx):
    r = http.get(url = ctx.params.who, secret_headers = {"X-Token": secret("env:ENGINE_TOKEN")})
    return {"said": r.out.body}


def proves(ctx):
    """Shows a service who runs the course."""
    http.get(url = ctx.params.who, secret_headers = {"X-Token": secret("identity:shop")})

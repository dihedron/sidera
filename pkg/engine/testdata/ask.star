load("@op//local", "local")

REQUIRES = requires(sidera = "[0.1.0,)")
PARAMS = params(who = param.string(default = "x"))

def main(ctx):
    local.read(src = "main.star")
    ok = approve("greet %s?" % ctx.params.who, timeout = "1h")
    local.read(src = "w0.star")
    more = approve("and again?")
    return "%s: %s, %s" % (ok.by, ok.comment, more.by)

def second(ctx):
    return approve("go on?", second_person = True).by

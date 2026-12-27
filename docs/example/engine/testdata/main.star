load("@op//local", "local")

REQUIRES = requires(sidera = "[0.15.0,)")
PARAMS = params(who = param.string(doc = "whom to greet"))

def main(ctx):
    local.write(dest = "greeting.txt", content = "hello " + ctx.params.who + "\n")
    return "greeted"

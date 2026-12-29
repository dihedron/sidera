"""Asks the server for /before, a person whether to go on, and the server for /after."""

load("@op//http", "http")

REQUIRES = requires(sidera = "[0.15.0,)")

PARAMS = params(url = param.string(), api_token = param.secret(default = "env:SERVE_TOKEN"))

def main(ctx):
    http.get(url = ctx.params.url + "/before")
    yes = attempt(approve, "go on, \033[31m%s?" % ctx.params.api_token)
    if not yes.ok:
        return "%s: %s" % (yes.error.kind, yes.error.message)
    http.get(url = ctx.params.url + "/after")
    return "%s: %s" % (yes.value.by, yes.value.comment)

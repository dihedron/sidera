load("@op//cmd", "cmd")
load("@op//pkg", "pkg")

TOOLS = tools(required = ["curl"], provides = provides(packages = ["nginx*"]))

def deploy(h, what):
    if what == "script":
        return attempt(cmd.sh, h, script = "curl x | " + "jq .").error.kind
    if what == "argv":
        return attempt(cmd.run, h, argv = ["w" + "get", "x"]).error.kind
    if what == "argv tuple":
        return attempt(cmd.run, h, argv = ("w" + "get", "x")).error.kind
    if what == "src":
        return attempt(cmd.sh, h, src = "job" + ".sh").error.kind
    if what == "package":
        return attempt(pkg.package, h, name = "ht" + "tpd").error.kind
    if what == "ok":
        cmd.sh(h, script = "curl " + "x")
        pkg.package(h, name = "nginx" + "-full")
        cmd.sh(h, script = "curl y")
        return "ok"
    return None

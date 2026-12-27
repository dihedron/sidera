load("@op//cmd", "cmd")
load("@op//pkg", "pkg")

TOOLS = tools(required = ["curl"], provides = provides(packages = ["nginx"]))

def main(ctx):
    h = ctx.fleet.host("web-00")
    cmd.sh(h, script = "curl x | jq .")
    cmd.sh(h, src = "job.sh")
    cmd.sh(h, script = ctx.params.s)
    cmd.run(h, argv = ["wget", ctx.params.s])
    pkg.package(h, name = "nginx")
    pkg.package(h, name = "httpd")
    pkg.package(h, name = ctx.params.s)
    cmd.run(h, argv = ("nc", ctx.params.s))

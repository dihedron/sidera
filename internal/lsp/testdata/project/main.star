"""A course for the tests of the server."""

load("@git//example.org/acme/web:web.star@v1", "publish")
load("@op//cmd", "cmd")
load("//lib/site.star", "PORT", "deploy")

PARAMS = params(
    site = param.string(default = "shop", doc = "the site"),
)

def main(ctx):
    """Runs the course."""
    hosts = ctx.fleet.select("all")
    for h in hosts:
        note = "𝒞é"; deploy(h, ctx.params.site, port = PORT)
        cmd.query(h, script = "id")
    publish(hosts)

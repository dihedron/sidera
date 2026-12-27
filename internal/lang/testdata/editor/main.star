"""A course for the tests of the editor."""

load("@op//t", "t")
load("//lib/web.star", "deploy", http = "PORT")

PARAMS = params(
    site = param.string(doc = "the site"),
)

def main(ctx):
    """Runs the course."""
    hosts = ctx.fleet.select("all")
    for h in hosts:
        r = t.on(h, name = ctx.params.site, mode = "a")
        log.info(h.address, r.changed, r.out)
    first = deploy([h for h in hosts], ctx.params.site, port = http)
    done = [x.name for x in first]
    return done

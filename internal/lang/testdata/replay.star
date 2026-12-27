load("@op//t", "t")

# Every kind of step, and what a course can tell of its outcome.
def main(ctx):
    all = t.all(name = "x")
    key = t.use(key = all.out.key)
    bad = attempt(t.fail, name = "no")

    def flaky():
        return t.flaky(name = "again").out.text

    third = retry(flaky, attempts = 3, delay = "1h")
    wait_for(ctx.fleet.host("h1"))
    away = attempt(wait_for, ctx.fleet.host("h2"), timeout = "1s")

    def each(h):
        return t.on(h, name = h.name).out.text

    names = parallel(ctx.fleet.all(), each).values()
    aside = join([spawn(each, ctx.fleet.host("h2"))])
    return [
        all.changed, all.diff, all.duration, all.out.n, all.out.f, all.out.b, all.out.list, all.out.map, all.out.none, all.out.raw,
        key.out.text, bad.ok, bad.error.kind, bad.error.message, bad.error.op, third,
        away.error.kind, away.error.message, names, aside,
    ]

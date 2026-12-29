load("@op//t", "t")

def main(ctx):
    t.all(name = "before")
    yes = approve("go on with %d hosts?" % len(ctx.fleet.all()), timeout = "1h")
    t.on(ctx.fleet.host("web-01"), name = "after")
    return [yes.by, yes.comment]

def caught(ctx):
    o = attempt(approve, "go on?")
    return [o.ok, o.error.kind, o.error.op, o.error.message]

def second(ctx):
    return approve("go on?", second_person = True).by

def in_parallel(ctx):
    parallel(ctx.fleet.all(), lambda h: approve("go on?"))

def in_spawn(ctx):
    join([spawn(approve, "go on?")])

def before_join(ctx):
    f = spawn(lambda: 1)
    approve("go on?")
    join([f])

def after_join(ctx):
    join([spawn(lambda: 1)])
    return approve("go on?").by

def too_long(ctx):
    approve("x" * 1001)

def empty(ctx):
    approve("")

def too_short(ctx):
    approve("go on?", timeout = "59s")

def too_late(ctx):
    approve("go on?", timeout = "721h")

def unknown_question(ctx):
    r = approve("first?")
    return is_known(approve("so says %s: go on?" % r.by))

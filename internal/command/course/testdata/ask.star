load("@op//local", "local")

PARAMS = params()

def main(ctx):
    local.read(src = "sidera.lock")
    ok = approve("Upgrade\n\x1b[31mthe rest?", timeout = "1h")
    return "%s says %s" % (ok.by, ok.comment)

def second(ctx):
    return approve("go on?", second_person = True).by

load("@op//http", "http")

REQUIRES = requires(sidera = "[0.15.0,)")

PARAMS = params(url = param.string(), api_token = param.secret(default = "env:SERVE_TOKEN"))

def main(ctx):
    print("a\0b")
    seen = parallel(ctx.fleet.all(), lambda h: http.get(url = ctx.params.url + "/one").out.body)
    two = http.get(url = ctx.params.url + "/two").out.body
    return [len(seen), two]

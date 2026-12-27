load("@op//http", "http")

PARAMS = params(url = param.string(), api_token = param.string(default = ""))

def main(ctx):
    one = http.get(url = ctx.params.url + "/one").out.body
    looks = parallel(ctx.fleet.all(), lambda h: http.get(url = ctx.params.url + "/host/" + h.name).out.body)
    two = http.get(url = ctx.params.url + "/two").out.body
    return [one, sorted(looks.values()), two, str(ctx.now)]

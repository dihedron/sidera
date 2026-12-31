load("@op//http", "http")

REQUIRES = requires(sidera = "[0.29.0,)")

PARAMS = params(url = param.string())

def main(ctx):
    http.get(url = ctx.params.url, secret_headers = {"Authorization": secret("identity:service")})

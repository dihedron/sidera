"""Asks a server for a page.

It changes nothing. <img src=y onerror=alert(1)>
"""

load("@op//http", "http")

REQUIRES = requires(sidera = "[0.15.0,)")

PARAMS = params(
    url = param.string(doc = "where to ask"),
    size = param.string(default = "small", enum = ["small", "large"]),
    api_token = param.secret(default = "env:SERVE_TOKEN"),
)

def main(ctx):
    print("<img src=x onerror=alert(1)><button hx-post='/logout'>\033[31mred")
    out = http.get(url = ctx.params.url + "/" + ctx.params.size).out.body
    return out

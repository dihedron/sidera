"""Asks a person whether to go on."""

REQUIRES = requires(sidera = "[0.15.0,)")

PARAMS = params(second = param.bool(default = False))

def main(ctx):
    return approve("<img src=x onerror=alert(1)>\033[31m go on?", second_person = ctx.params.second).by

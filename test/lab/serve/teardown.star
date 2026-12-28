"""Deletes the machines of PostgreSQL, the network and the project."""

load("@op//local", "local")
load("@git//github.com/dihedron/sidera-module-library:lxd-nodes/nodes.star@v0.12.0", "connect", "read", "teardown")

REQUIRES = requires(sidera = "[0.18.0,)", modules = {"github.com/dihedron/sidera-module-library": "[0.12.0,)"})
PARAMS = params(project = param.string())

def main(ctx):
    spec = read(local.read(src = "nodes.yaml").out.content)
    if ctx.params.project != spec.project:
        fail("give the name of the project, %s" % spec.project)
    teardown(connect(spec), spec)

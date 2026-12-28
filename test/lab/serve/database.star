"""The machines of PostgreSQL, the cluster on them, and the two roles of the
server: sidera, which owns the database, is that of the workers."""

load("@op//local", "local")
load("@git//github.com/dihedron/sidera-module-library:lxd-nodes/nodes.star@v0.12.0", "setup")
load("@git//github.com/dihedron/sidera-module-library:patroni/cluster.star@v0.12.0", "cluster", "database", "settings")

REQUIRES = requires(sidera = "[0.18.0,)", modules = {"github.com/dihedron/sidera-module-library": "[0.12.0,)"})

def main(ctx):
    hosts = setup(ctx.fleet, lambda f: local.read(src = f).out.content, nodes = "nodes.yaml")
    s = settings(scope = "pg", clients = ["10.242.0.0/24"])
    leads = cluster(hosts, s)
    for name in ["sidera", "sidera_web"]:
        local.password(dest = "secrets/%s.password" % name)
        database(hosts, s, name, secret("file:secrets/%s.password" % name))
    return leads

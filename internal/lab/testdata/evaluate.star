load("@op//cmd", "cmd")
load("@op//conn", "conn")
load("@op//facts", "facts")
load("@op//file", "file")
load("@op//pkg", "pkg")
load("@op//service", "service")
load("@op//system", "system")
load("@op//user", "user")

TOOLS = tools(optional = ["sleep"], provides = provides(packages = ["rsync", "jq", "no-such-package-at-all"]))

def look(h):
    version = pkg.package(h, name = "rsync").out.version.split("-")[0]
    f = facts.gather(h, subsets = ["os", "hardware", "net", "mounts", "packages", "services"]).out
    assert_(not pkg.package(h, name = "rsync", version = version).changed, "version")
    assert_("rsync" in f.packages, "packages")
    assert_("lab" in f.services, "services: " + str(f.services))
    assert_("ipv4" in [a.family for a in f.net.addresses], "addresses")
    assert_(f.hardware.cpus > 0, "cpus")
    assert_(len(f.mounts) > 0 and f.mounts[0].type != "" and ("rw" in f.mounts[0].options or "ro" in f.mounts[0].options), "mounts")
    assert_(attempt(pkg.package, h, name = "no-such-package-at-all").error != None, "a package that does not exist")
    assert_(attempt(service.service, h, name = "nope", state = "started").error.kind == "precondition", "a service that does not exist")
    service.service(h, name = "lab", state = "started")
    service.restart(h, name = "lab")
    service.reload(h, name = "lab")
    assert_(service.service(h, name = "lab").out.active, "active")
    service.service(h, name = "lab", state = "stopped")
    assert_(facts.getent(h, db = "services", key = "ssh").out.fields[:1] != ["x"], "getent")
    return [f.os, conn.ping(h).out.user, len(f.packages)]

def main(ctx):
    h = host("a")
    return EXPR

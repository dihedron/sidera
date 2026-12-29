"""The machines of the lab, as lab.env has them: the same names, and host
parts of the addresses. The fleet comes from the LXD plugin, which reads
the user.sidera.* keys instance() sets (sidera.yaml)."""

# packages: what cloud-init installs; mirror: Arch's own, as the one of the
# image was out of reach (2026-12-19); become and groups: of the host in the
# fleet, by default sudo and systemd; disk: for an image that is larger than
# the others. The image sidera-rocky10 is made by rocky10.sh.
MACHINES = [
    {"name": "ubuntu", "image": "ubuntu:24.04", "host": 10, "snapshot": True, "data_disk": "6GiB"},
    {"name": "debian", "image": "images:debian/12/cloud", "host": 11},
    {"name": "alma", "image": "images:almalinux/9/cloud", "host": 12, "groups": "systemd,selinux"},
    {"name": "alpine", "image": "images:alpine/3.23/cloud", "host": 13, "packages": "doas, openssh-server", "become": "doas", "groups": "openrc"},
    {"name": "suse", "image": "images:opensuse/16.0/cloud", "host": 14, "packages": "sudo, openssh"},
    {"name": "arch", "image": "images:archlinux/cloud", "host": 15, "packages": "sudo, openssh", "mirror": True},
    {"name": "rocky", "image": "images:rockylinux/9/cloud", "host": 16, "snapshot": True, "data_disk": "6GiB", "groups": "systemd,selinux"},
    {"name": "ubuntu26", "image": "ubuntu:26.04", "host": 17},
    {"name": "rocky10", "image": "sidera-rocky10", "host": 18, "disk": "12GiB", "groups": "systemd,selinux"},
]

OWNER = "user.sidera-lab"

def lab_params(**more):
    """The parameters of the lab's courses: lab.sh passes those of lab.env."""
    return params(
        project = param.string(default = "sidera-lab"),
        network = param.string(default = "sr-lab"),
        subnet = param.string(default = "10.247.0"),  # the first three parts of a /24
        pool = param.string(default = "sidera-lab"),
        pool_driver = param.string(default = "dir"),
        storage = param.string(default = ""),  # the pool's directory; empty: where LXD keeps its own
        cpus = param.string(default = "2"),
        memory = param.string(default = "1GiB"),
        disk = param.string(default = "5GiB"),
        only = param.list(of = "string", default = []),  # some machines; empty: all
        **more
    )
SNAPSHOT = "baseline"

def chosen(only):
    """The machines named in only, or all of them."""
    names = [m["name"] for m in MACHINES]
    for n in only:
        if n not in names:
            fail("no machine %s: %s" % (n, ", ".join(names)))
    return [m for m in MACHINES if not only or m["name"] in only]

def instance(p, m, user_data):
    """The config and devices of a machine, as lab.star makes it."""
    devices = {
        "root": {"type": "disk", "path": "/", "pool": p.pool, "size": m.get("disk", p.disk)},
        "eth0": {"type": "nic", "network": p.network, "name": "eth0", "ipv4.address": "%s.%d" % (p.subnet, m["host"])},
    }
    if "data_disk" in m:
        devices["data"] = {"type": "disk", "pool": p.pool, "source": m["name"] + "-data"}
    config = {
        "limits.cpu": p.cpus,
        "limits.memory": p.memory,
        "security.secureboot": "false",
        "cloud-init.user-data": user_data,
        "user.sidera.become": m.get("become", "sudo"),
        "user.sidera.groups": m.get("groups", "systemd"),
    }
    return config, devices

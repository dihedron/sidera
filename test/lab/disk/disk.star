"""The lab of the operations of disk: see disk.sh. Each function is a course of its own."""

load("@op//disk", "disk")
load("@op//file", "file")
load("@op//system", "system")

REQUIRES = requires(sidera = "[0.18.0,)")

PARAMS = params(share = param.string(default = "50%", doc = "the size of the volume pg"))

# How LXD names the three spare disks of a machine: a, b and c.
ID = "/dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_lxd_data%s"

def _host(ctx):
    return ctx.fleet.select("group:disk")[0]

def flow(ctx):
    """Volumes on one disk and partitions on another, used at once and at each start.

    Args:
      ctx (ctx): the context of the run.

    Returns:
      list[bool]: what changed: all of it at first, and nothing the second time.
    """
    h = _host(ctx)
    group = disk.volume_group(h, name = "data", devices = [ID % "a"], _become = True)
    out = [group.changed]

    def used(device, fstype, path):
        fs = disk.filesystem(h, device = device, fstype = fstype, _become = True)
        out.append(fs.changed)
        if fstype != "swap":
            file.directory(h, path = path, _become = True)
        out.append(system.mount(h, path = path, src = "UUID=" + fs.out.uuid, fstype = fstype, options = ["nofail"], _become = True).changed)

    pg = disk.volume(h, group = "data", name = "pg", size = ctx.params.share, _become = True)
    used(pg.out.device, "xfs", "/srv/pg")
    log = disk.volume(h, group = "data", name = "log", size = "512MiB", _become = True)
    used(log.out.device, "ext4", "/srv/log")
    parts = [{"name": "swap", "size": "256MiB", "type": "swap"}, {"name": "rest", "size": "rest"}]
    p = disk.partitions(h, device = ID % "b", parts = parts, grow = True, _become = True)
    used(p.out.devices["swap"], "swap", "none")
    used(p.out.devices["rest"], "ext4", "/srv/rest")
    return out + [pg.changed, log.changed, p.changed]

def refuse(ctx):
    """Tries to use each device of /root/cases, all of which have something on them.

    Args:
      ctx (ctx): the context of the run.

    Returns:
      int: how many times it tried.

    Fails:
      When an operation changes one of them.
    """
    h = _host(ctx)
    tried = 0
    for line in file.read(h, path = "/root/cases").out.text.strip().split("\n"):
        name, device = line.split(" ")
        for r in [
            attempt(disk.filesystem, h, device = device, fstype = "ext4", _become = True),
            attempt(disk.filesystem, h, device = device, fstype = "xfs", _become = True),
            attempt(disk.volume_group, h, name = "bad", devices = [device], _become = True),
            attempt(disk.partitions, h, device = device, parts = [{"name": "x", "size": "rest"}], _become = True),
        ]:
            tried += 1
            if not r.error and r.value.changed:
                fail("%s on %s was not refused" % (name, device))
    return tried

def kill(ctx):
    """What is killed at random moments, and must be finished by the next run.

    Args:
      ctx (ctx): the context of the run.
    """
    h = _host(ctx)
    parts = [{"name": "one", "size": "512MiB", "type": "lvm"}, {"name": "two", "size": "300MiB"}]
    p = disk.partitions(h, device = ID % "c", parts = parts, _become = True)
    disk.volume_group(h, name = "kt", devices = [p.out.devices["one"]], _become = True)
    v = disk.volume(h, group = "kt", name = "v", size = "200MiB", _become = True)
    disk.filesystem(h, device = v.out.device, fstype = "ext4", _become = True)
    disk.filesystem(h, device = p.out.devices["two"], fstype = "xfs", _become = True)

# disk.list

Lists the disks, partitions and volumes of a host.

It tells which of them are empty, so that a course can look for the disk that it needs. A device is empty if nothing uses it, no tool finds anything on it, and its first 4 MiB and its last 1 MiB are zeros; reason says what is in the way. It needs _become, and Linux.

Fails:
  With missing_tool without lsblk, or without the blkid and wipefs of util-linux. With permission without root. With unsupported on the BSDs.

Example:
  free = [d for d in disk.list(h, _become = True).out.disks if d.empty and d.kind == "disk"]

# disk.partitions

Divides an empty disk into partitions, or adds some to a disk that has them.

It writes a GPT. On a disk that has one, the partitions that are there must come first in parts, in their order, with the same names, and none smaller than its size in the list; those behind them are added. None is ever removed, moved or made smaller. A name is all that tells one from another.

With grow = True the last partition gets what is free behind it, such as on a virtual machine whose disk was made larger. Its file system does not grow with it: disk.filesystem does that.

A disk that is only for data needs no partitions: give it to disk.volume_group, or to disk.filesystem. It needs _become, and Linux.

Fails:
  With precondition when the disk is not empty and has no GPT that fits: see disk.list. With missing_tool without sfdisk. With invalid_argument for a list that cannot be a table. With permission without root.

Example:
  p = disk.partitions(h, device = "/dev/disk/by-id/virtio-data", parts = [{"name": "logs", "size": "10GiB"}, {"name": "data", "size": "rest", "type": "lvm"}], _become = True)
  disk.filesystem(h, device = p.out.devices["logs"], fstype = "ext4", _become = True)

# disk.volume_group

Makes a volume group of LVM out of empty disks, or adds some to it.

Devices that the group has stay in it, also when they are not in the list any more; the log then names them. When a disk has grown, the group gets the room.

It writes only to a device that it has shown to be empty: see disk.list. It cannot be told to go ahead. It needs _become, Linux and lvm2.

Fails:
  With precondition when a device is not empty or belongs to another group, or when the group lacks a disk. With missing_tool without lvm. With permission without root.

Example:
  disk.volume_group(h, name = "data", devices = ["/dev/disk/by-id/virtio-data"], _become = True)

# disk.volume

Makes a volume in a volume group, or makes it larger.

A size of "20GiB" is rounded up to what the group can give. A share such as "80%" is of the whole group, so the volume grows with it. A share such as "100%FREE" is of what is free when the volume is made, and is not looked at again.

It never makes a volume smaller, as that cuts off data. The file system does not grow with it: disk.filesystem does that. A new volume may lie where an old one was, so its beginning and its end are cleared; nobody has used it yet. It needs _become, Linux and lvm2.

Fails:
  With precondition when the group is not there or has too little room, or when the volume is larger than size. With missing_tool without lvm. With permission without root.

Example:
  v = disk.volume(h, group = "data", name = "pg", size = "80%", _become = True)

# disk.filesystem

Makes a file system on an empty device, or makes it larger.

If the device has a file system of that kind, it stays, and only its label and its size may change. If it has anything else, or data that no tool knows, the operation fails, also in a simulation: it never erases anything, and cannot be told to. The error says what is there and how to clear it by hand.

A device that grew takes its file system along, unless grow is False. An ext4 grows with or without being mounted, an xfs only while it is mounted, and swap not at all.

Name the device in a way that stays, such as "/dev/disk/by-id/virtio-data" or "/dev/data/pg": with "/dev/sdb" there is a warning, as another disk may have that name after a restart. It needs _become, and Linux.

Fails:
  With precondition when the device is not empty, or is not there. With missing_tool without mkfs of that kind, or without the blkid and wipefs of util-linux. With invalid_argument for a label that does not fit. With permission without root.

Example:
  fs = disk.filesystem(h, device = "/dev/data/pg", fstype = "xfs", _become = True)
  file.directory(h, path = "/srv/pg", _become = True)
  system.mount(h, path = "/srv/pg", src = "UUID=" + fs.out.uuid, fstype = "xfs", options = ["nofail"], _become = True)

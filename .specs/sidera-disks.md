# Disks: partitions, volumes and file systems

Status: **implemented**; approved on 2026-12-29, with the points of section 10. Backlog B-72. Operations of the core; [sidera-ansible-gaps.md](sidera-ansible-gaps.md) §3.4 (`system.mount`) is the step after them.

## 1. Purpose

A server gets a second disk for its data. `system.mount` can mount a file system, but nothing in sidera can make one. Ansible has `parted`, `lvg`, `lvol` and `filesystem`. Here:

```python
def data(h):
    disk.volume_group(h, name = "data", devices = ["/dev/disk/by-id/virtio-data"], _become = True)
    volume = disk.volume(h, group = "data", name = "pg", size = "80%", _become = True)
    fs = disk.filesystem(h, device = volume.out.device, fstype = "xfs", _become = True)
    file.directory(h, path = "/srv/pg", _become = True)
    system.mount(h, path = "/srv/pg", src = "UUID=" + fs.out.uuid, fstype = "xfs", options = ["nofail"], _become = True)
```

**The rule above all others: none of these operations erases data.** They write to a device that they have shown to be empty, or they extend what is there. There is no `force`. Whoever wants to use a disk again empties it first, by hand or with a `cmd.run` that says so.

Not here: removing or shrinking anything; RAID, encryption (LUKS), thin volumes, snapshots, Btrfs, ZFS, multipath; the BSDs. Each can follow when somebody needs it.

## 2. Operations of the core, not a module

By the rule of `sidera-ansible-gaps.md` §2, what writes files and runs commands is a module. These are different in one way: a mistake cannot be undone.

- In the core their checks are ours, and marked *known*. In a module they would be *claimed* (`sidera-operation-marks.md`), so a simulation would be worth less exactly where it matters most.
- They return typed values, such as a UUID, that the next step needs. In a simulation these are Unknown, and `system.mount` reports what it would do.
- They need no particular distribution, and `system.mount` is in the core already.

They call tools that the host has: `lsblk`, `blkid`, `wipefs`, `sfdisk` (util-linux), `lvm`, and `mkfs`, `resize2fs` or `xfs_growfs`. A tool that is not there is `missing_tool`, with the package to install. BusyBox versions of them say too little; on Alpine the packages are needed.

## 3. The operations

### 3.1 `disk.list`

Asks only. The block devices of a host: `path`, `by_id`, `size`, `model`, `serial`, `type`, `fstype`, `uuid`, `label`, `mounts`, `parent`, and `empty` as in section 4. A course can choose a disk with it, such as the one that is empty and has 100 GiB.

### 3.2 `disk.partitions`

```python
disk.partitions(h, device = "/dev/disk/by-id/...", parts = [{"name": "boot", "size": "1GiB"}, {"name": "data", "size": "rest", "type": "lvm"}], _become = True)
```

- It writes a GPT on an empty disk. On a disk that has one, the partitions that are there must be the first ones of the list, with the same names and at least the sizes that the list has; new ones are added behind them. Anything else is refused.
- `size = "rest"`, for the last one, takes what is left. With `grow = True`, the last partition grows when the disk did. This is for a virtual machine whose disk was made larger.
- Boundaries are aligned to 1 MiB. The kernel must have read the new table before the operation ends.
- Returns the paths of the partitions, by name.

A disk that is only for data needs no partitions. The manual recommends to use it whole with LVM.

### 3.3 `disk.volume_group`

`disk.volume_group(h, name, devices)` makes each device a physical volume, if it is empty, and the group of them. More devices extend the group. One that belongs to another group is refused, and one that is in the group but not in the list is reported and stays. If a device has grown, its physical volume grows with it.

### 3.4 `disk.volume`

`disk.volume(h, group, name, size)` makes a logical volume. `size` is an amount (`"20GiB"`), or a share of the group (`"80%"`) or of what is free (`"100%FREE"`).

- A larger size extends the volume. A smaller one is refused. A share of what is free counts when the volume is made, and not again, or each run would extend it.
- A new volume can lie where an old one was, with the old data in it. Its first and last parts are therefore cleared when it is made: they belonged to nobody. This is the only place where an operation writes over old bytes.
- Returns the path, `/dev/GROUP/NAME`.

### 3.5 `disk.filesystem`

`disk.filesystem(h, device, fstype, label = "", grow = True)` makes `ext4`, `xfs` or `swap` on an empty device.

- With the same `fstype` there already, it is done. Another one is refused.
- Another `label` is set, where that works without unmounting.
- With `grow`, a file system that is smaller than its device grows to it. `xfs` has to be mounted for that: if it is not, this is `precondition`.
- Returns `uuid`, for `system.mount`.

`system.mount` does not turn swap on. That is a small addition to it, `fstype = "swap"`, in the same release.

## 4. What counts as empty

All of these must hold, and the check and the change happen in one script, under a lock on the device that `udev` respects too:

1. It is a block device, and not read only.
2. Neither it nor a part of it is mounted, used as swap, or held by another device (LVM, RAID, encryption, a virtual machine that has it open).
3. It has no partitions, and is not the disk that the system runs from.
4. `blkid` and `wipefs` find no signature: no file system, no RAID, no LVM, no partition table.
5. The first 4 MiB and the last 1 MiB are zeros. Databases on raw devices and some encryption leave no signature. This finds them.

A disk that was used before and has rubbish in it fails at 5. That is on purpose: the error names the first byte that is not zero, and the command to clear the disk.

If a simulation finds a device not empty, it fails as the run would.

## 5. Naming the right disk

`/dev/sdb` can be another disk after a restart. A name in `/dev/disk/by-id` or `by-path` stays. The operations accept both, as some virtual disks have nothing else, and the diff shows the size, the model and the serial number of the disk that was found. With a name such as `/dev/sdb`, there is a warning.

Device files that are links are followed once, at the start. The kernel's name is used from then on, so that nobody can lead the second command to another disk.

## 6. Threat model

| Threat | Mitigation | What remains |
| --- | --- | --- |
| The wrong disk is erased | Only empty devices are written to (section 4); no `force`; the diff names size, model and serial | Data that begins and ends with zeros and has no signature |
| Something changes between the check and the change | One script, one lock, one device number | A program that opens the disk and ignores the lock |
| A run is cut off between two steps | Each operation is one command that writes, and the next run goes on from what it finds. A half-made file system has a signature or a first block that is not zero, so it is refused | Clearing it by hand |
| Old data of somebody else shows up in a new volume | `mkfs` hides it; the ends of a new volume are cleared | The blocks between them, for whoever reads the raw device. Only root can |
| A full or growing disk stops the host | Growing works while mounted; nothing shrinks | |
| Names and labels from a disk that an attacker prepared | Output is read as JSON where the tool has it, checked in Go, with a fuzz target; it is never run or used as a path | Faults in the tools themselves |

## 7. Tests

- Unit tests with the recorded output of the tools; fuzz targets for the readers of `lsblk`, `sfdisk` and `lvm`; the conformance test for each operation.
- A lab of its own on LXD virtual machines, with three extra disks each: Debian 13, Ubuntu 24.04 and 26.04, AlmaLinux 9 and 10, Alpine. Made twice, grown while mounted, restarted, and mounted again by `system.mount`.
- **The tests that matter most are the refusals.** For each of these, the disk must have the same checksum before and after: a file system, a partition table, LVM, RAID, LUKS, swap, a mounted disk, the disk of the system, a raw database, one byte at the start, one at the end.
- The run is killed at random moments, twenty times for each operation, and then repeated.

None of this runs on the controller or in a container with the disks of the controller: the operations are tried on virtual machines only.

## 8. Steps

1. `disk.list` and `disk.filesystem`, with the check of section 4 and swap in `system.mount`. This is enough for most data disks.
2. `disk.volume_group` and `disk.volume`.
3. `disk.partitions`.

Each is a pull request; one release of sidera has all of them.

## 9. What building settled

- **A new volume has another name until its ends are cleared**: `pg.sidera-new`, then `pg`. If a run is cut off in between, the next one clears it and gives it its name. Nobody can have used the volume `pg` before that, so what is cleared was never anybody's.
- `vgcreate` runs without the lock on the device, as LVM has its own and `udev` must see the new physical volumes. It gets no answer when it finds a signature, and then stops.
- Things grow only when there are more than 16 MiB to win: file systems, physical volumes and tables all leave some room at the end.
- What is not there yet, such as a device or a volume group, is a change in a simulation, as another operation of the same course may make it. The run fails when it gets there.
- A partition is told from another by its name and its place in the list. The type and the size of one that is there must fit too.

- A device is known by its number, as LVM's names are links with `udev` and device files without it (Alpine).
- A run that is killed while `sfdisk` writes can leave half a table. That disk is refused until it is cleared by hand, as nobody can tell it from data. After the table is written, the next run finishes.
- A tool that dies while sidera looks at a device counts as "not empty".
- The lab is `test/lab/disk`.

## 10. Approved

1. Operations of the core, in the namespace `disk`, and not a module of the library.
2. No operation erases, shrinks or removes, and there is no `force`.
3. A disk with anything but zeros at its ends is not empty, even without a signature.
4. Linux only, with `ext4`, `xfs` and `swap`. RAID, encryption and the others wait until somebody needs them.
5. `/dev/sdb` is accepted with a warning, not refused.

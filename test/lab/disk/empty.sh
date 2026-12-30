#!/bin/sh
# In the machine: empties the third spare disk, on which "kill" of disk.star works.
d=$(readlink -f /dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_lxd_datac)
lvm vgremove -qq -f kt
lvm pvremove -qq -f "${d}1"
for i in "${d}1" "${d}2" "$d"; do wipefs -qa "$i"; done
dd if=/dev/zero of="$d" bs=1M count=900
dd if=/dev/zero of="$d" bs=1M seek=2047 count=1
partx -d "$d"
sync

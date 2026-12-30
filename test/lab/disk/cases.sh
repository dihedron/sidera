#!/bin/bash
# In the machine: "cases.sh make" makes devices that have something on them, one of
# each kind, and lists them in /root/cases; "cases.sh sums" prints their checksums.
set -u
cd /root || exit 1
n=20
node() { [ -e "/dev/loop$n" ] || mknod "/dev/loop$n" b 7 "$n"; }
# dev NAME [SIZE] makes a device of zeros and sets D
dev() {
	truncate -s 0 "case-$1"
	truncate -s "${2:-64M}" "case-$1"
	node
	D=/dev/loop$n
	losetup "$D" "case-$1"
	echo "$1 $D" >>cases
	n=$((n + 1))
}
must() { "$@" >/dev/null 2>&1 || echo "FAILED $*"; }
byte() { printf x | dd of="$D" bs=1 seek="$1" conv=notrunc 2>/dev/null; }

if [ "$1" = make ]; then
	: >cases
	dev ext4 && must mkfs.ext4 -q "$D"
	dev xfs 400M && must mkfs.xfs -q "$D"
	dev swap && must mkswap "$D"
	dev gpt && echo ',+' | must sfdisk -X gpt "$D"
	dev dos && echo ',+' | must sfdisk -X dos "$D"
	dev lvm && must lvm pvcreate --config 'devices{use_devicesfile=0}' "$D"
	dev raid && must mdadm --create /dev/md9 --run --level=1 --raid-devices=2 --metadata=1.2 "$D" missing && must mdadm --stop /dev/md9
	dev luks && echo pw | must cryptsetup luksFormat -q --pbkdf pbkdf2 --pbkdf-force-iterations 1000 "$D" -
	dev first-byte && byte 0
	dev end-of-4-mib && byte 4194303
	dev start-of-last-mib && byte 66060288
	dev last-byte && byte 67108863
	dev database && dd if=/dev/urandom of="$D" bs=8192 count=200 seek=100 conv=notrunc 2>/dev/null
	dev small 4M
	dev mounted && must mkfs.ext4 -q "$D" && mkdir -p /mnt/case && must mount -o ro,noload "$D" /mnt/case
	truncate -s 64M case-read-only
	node
	losetup -r "/dev/loop$n" case-read-only
	echo "read-only /dev/loop$n" >>cases
	root=$(findmnt -no SOURCE /)
	echo "root $root" >>cases
	echo "system-disk /dev/$(lsblk -no PKNAME "$root")" >>cases
fi
sync
echo 3 >/proc/sys/vm/drop_caches
sha256sum case-*

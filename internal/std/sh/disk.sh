# What the operations of disk share. The rule above all others: nothing is written to
# a device that is not shown to be empty, in the same script and under its lock.

# disk_ready: Linux and root, as others cannot even look; and blkid and wipefs of
# util-linux, as those of BusyBox do not look closely.
disk_ready() {
	[ "$(sr_os)" = Linux ] || sr_fail "the operations of disk are for Linux" unsupported
	[ "$(id -u)" = 0 ] || sr_fail "disks need root, and this is $(id -un): pass _become = True" permission
	if ! sr_have wipefs || ! sr_have blkid || ! blkid -V 2>&1 | grep -q util-linux; then
		sr_fail "blkid and wipefs of util-linux are needed: install util-linux, or on Alpine blkid and wipefs" missing_tool
	fi
}

# disk_name PATH prints the kernel's name of a device, such as /dev/dm-0, by its number:
# without udev, /dev/mapper/x is no link to it but a device file too.
disk_name() {
	number=$(stat -L -c '%t %T' -- "$1" 2>/dev/null) || return 1
	name=$(sed -n 's/^DEVNAME=//p' "/sys/dev/block/$((0x${number% *})):$((0x${number#* }))/uevent" 2>/dev/null)
	[ -n "$name" ] && [ -b "/dev/$name" ] && echo "/dev/$name"
}

# disk_find PATH sets dev, the kernel's name of the device, and sys, what /sys has of
# it. The name is looked up once: nobody can lead what follows to another device.
disk_find() {
	[ -e "$1" ] || return 1
	[ -b "$1" ] || sr_fail "$1 is not a block device" invalid_argument
	dev=$(disk_name "$1") || sr_fail "the kernel does not know the device $1" precondition
	sys=/sys/class/block/$(printf '%s\n' "${dev#/dev/}" | tr / '!')
}

# disk_mounts prints where the device is mounted.
disk_mounts() { SR_D=$(cat "$sys/dev") awk '$3 == ENVIRON["SR_D"] { print $5 }' /proc/self/mountinfo; }

# disk_dirty FROM MIB LEAST prints where the first byte is that is not zero, in the MIB
# from the one numbered FROM; "zeros" if there is none, and "unreadable" if it got less
# than LEAST of them. If a part of it is killed, it prints nothing, which is no "zeros".
# od leaves out lines that repeat, and ends with the total.
disk_dirty() {
	dd if="$dev" bs=1048576 skip="$1" count="$2" 2>/dev/null | od -A d -t x1 | awk -v from="$1" -v least="$3" '
		{ for (i = 2; i <= NF; i++) if ($i != "00") { found = 1; printf "%.0f\n", from * 1048576 + $1 + i - 2; exit } }
		{ total = $1 }
		END { if (!found) print (total < least * 1048576 ? "unreadable" : "zeros") }'
}

# disk_reason prints why the device is not empty; nothing if it is.
disk_reason() {
	[ "$(cat "$sys/ro")" = 0 ] || { echo "it is read only" && return; }
	for part in "$sys"/*/partition; do
		[ ! -e "$part" ] || { echo "it has partitions" && return; }
	done
	for holder in "$sys"/holders/*; do
		[ ! -e "$holder" ] || { echo "it belongs to ${holder##*/}, such as a volume group, a RAID or an encrypted device" && return; }
	done
	at=$(disk_mounts | sed 1q)
	[ -z "$at" ] || { echo "it is mounted at $at" && return; }
	while read -r swap _; do
		[ "$(disk_name "$swap")" != "$dev" ] || { echo "it is in use as swap" && return; }
	done </proc/swaps
	code=0
	found=$(blkid -p -o export "$dev" 2>/dev/null) || code=$?
	kind=$(printf '%s\n' "$found" | sed -n -e 's/^TYPE=//p' -e 's/^PTTYPE=/a partition table, /p' | sed 1q)
	[ -z "$kind" ] || { echo "there is $kind on it" && return; }
	# for a partition it finds what the table says of it, which is nothing on it
	[ "$code" != 0 ] || printf '%s\n' "$found" | grep -qv -e '^DEVNAME=' -e '^PART_ENTRY_' || code=2
	[ "$code" = 2 ] || { echo "blkid cannot tell what is on it" && return; }
	signs=$(wipefs -n "$dev" 2>&1) || signs=unknown
	[ -z "$signs" ] || { echo "wipefs finds something on it" && return; }
	size=$(($(cat "$sys/size") / 2048))
	[ "$size" -ge 8 ] || { echo "it is smaller than 8 MiB" && return; }
	byte=$(disk_dirty 0 4 4)
	# the last one may be cut short, so two
	[ "$byte" != zeros ] || byte=$(disk_dirty "$((size - 1))" 2 1)
	case $byte in
	zeros) return ;;
	unreadable | '') echo "it cannot be read" && return ;;
	esac
	echo "it has data that nothing here knows, from byte $byte: if it may go, clear it with: wipefs -a $dev; dd if=/dev/zero of=$dev bs=1M count=4; dd if=/dev/zero of=$dev bs=1M seek=$((size - 1))"
}

# disk_lock keeps udev, and others that ask, off the disk until the script ends.
disk_lock() {
	sr_have flock || sr_missing flock
	whole=$dev
	[ ! -e "$sys/partition" ] || whole=/dev/$(basename "$(dirname "$(readlink -f "$sys")")" | tr '!' /)
	exec 9<"$whole"
	n=0
	until flock -n 9; do
		[ "$n" -lt 30 ] || sr_fail "another program keeps $whole locked" precondition
		n=$((n + 1))
		sleep 1
	done
}

# disk_must_be_empty: the last look, under the lock.
disk_must_be_empty() {
	why=$(disk_reason)
	[ -z "$why" ] || sr_fail "$dev is not empty: $why" precondition
}

# disk_settle waits until udev has made the links of what changed.
disk_settle() {
	exec 9<&-
	! sr_have udevadm || udevadm settle --timeout=30 >&2 3>&- || true
}

# disk_who reports whose device it is, for the diff.
disk_who() {
	sr_emit out dev "$dev"
	sr_emit out size "$(($(cat "$sys/size") * 512))"
	[ ! -r "$sys/device/model" ] || sr_emit out model "$(tr -s ' ' <"$sys/device/model")"
	! sr_have lsblk || sr_emit out serial "$(lsblk -dno SERIAL "$dev" 2>/dev/null | sed 1q)"
}

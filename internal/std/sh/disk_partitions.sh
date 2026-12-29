# disk_partitions: ACTION DEVICE [LAST]
# look reports the device, why it is not empty, and its table as sfdisk has it.
# make writes the table that is on standard input to an empty disk.
# append adds the partitions on standard input behind those that are there.
# read makes the kernel read the table again: a run may have been cut off before that.
# grow LAST makes the partition of that number as large as the disk allows.
action=$1
disk_ready
sr_have sfdisk || sr_fail "sfdisk is not installed: install fdisk, util-linux, or on Alpine sfdisk" missing_tool
if ! disk_find "$2"; then
	[ "$action" != look ] || exit 0
	sr_fail "there is no device $2" precondition
fi
[ ! -e "$sys/partition" ] || sr_fail "$dev is a partition, not a disk" invalid_argument

# told: the kernel has the new table too, though a partition may be in use
told() {
	! sr_have partx || partx -u "$dev" >&2 3>&- 9>&- || true
	disk_settle
	want=$(sfdisk -d "$dev" 2>/dev/null | grep -c '^/dev/')
	n=0
	while
		have=0
		for part in "$sys"/*/partition; do [ ! -e "$part" ] || have=$((have + 1)); done
		[ "$have" != "$want" ]
	do
		[ "$n" -lt 20 ] || sr_fail "the kernel did not take the new table of $dev: restart the host"
		n=$((n + 1))
		sleep 0.5
	done
}

case $action in
look)
	disk_who
	sr_emit out table "$(sfdisk --json "$dev" 2>/dev/null)"
	sr_emit out reason "$(disk_reason)"
	list=$(sr_mktemp)
	for part in "$sys"/*/partition; do
		[ ! -e "$part" ] || printf '%s /dev/%s\n' "$(cat "${part%/*}/size")" "$(basename "${part%/*}" | tr '!' /)"
	done >"$list"
	# the size, in 512 bytes, and the path of each that the kernel knows
	sr_emit out paths "$(cat "$list")"
	rm -f -- "$list"
	;;
make)
	disk_lock
	disk_must_be_empty
	sfdisk -q --wipe never --wipe-partitions never "$dev" >&2 3>&- || sr_fail "cannot write the partitions of $dev"
	told
	;;
append)
	disk_lock
	sfdisk -q --append --no-reread --wipe never --wipe-partitions never "$dev" >&2 3>&- || sr_fail "cannot add partitions to $dev"
	told
	;;
read)
	disk_lock
	told
	;;
grow)
	disk_lock
	echo ", +" | sfdisk -q -N "$3" --no-reread --wipe never --wipe-partitions never "$dev" >&2 3>&- || sr_fail "cannot make partition $3 of $dev larger"
	told
	;;
esac

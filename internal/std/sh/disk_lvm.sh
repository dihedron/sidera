# disk_lvm: ACTION GROUP ARG...
# group DEVICE... reports the group, its devices, and each of DEVICE.
# create and extend DEVICE... make the group, or add to it; the devices must be empty.
# grow DEVICE... makes their physical volumes as large as they are.
# volume NAME reports a logical volume and its group.
# add NAME EXTENTS makes one; finish NAME goes on where add was cut off.
# enlarge NAME EXTENTS
action=$1 group=$2
shift 2
disk_ready
sr_have lvm || sr_fail "lvm is not installed: install lvm2" missing_tool

# ask COMMAND FIELDS ARG...: a table of lvm, in bytes, with blanks between, in told. No
# answer is a failure, not an empty table: there would seem to be no volume.
ask() {
	command=$1 fields=$2
	shift 2
	told=$(lvm "$command" --noheadings --nosuffix --units b --separator ' ' -o "$fields" "$@" 3>&-) || sr_fail "lvm does not answer: $command"
}
# finish NAME: a new volume may lie where an old one was, so its ends are cleared. It
# has another name until then: what is cleared was never seen, or used, as NAME.
finish() {
	# where nothing does so at the start of the host
	lvm lvchange -q -ay "$group/$1.sidera-new" </dev/null >&2 3>&- || sr_fail "cannot activate the new volume $1"
	disk_find "/dev/$group/$1.sidera-new" || sr_fail "the new volume $1 has no device"
	size=$(($(cat "$sys/size") / 2048))
	if ! dd if=/dev/zero of="$dev" bs=1048576 count=4 conv=notrunc,fsync 2>/dev/null ||
		! dd if=/dev/zero of="$dev" bs=1048576 seek="$((size - 1))" count=1 conv=notrunc,fsync 2>/dev/null; then
		sr_fail "cannot clear the new volume $1"
	fi
	lvm lvrename -q "$group" "$1.sidera-new" "$1" </dev/null >&2 3>&- || sr_fail "cannot finish the new volume $1"
	disk_settle
}

case $action in
group)
	ask vgs vg_name,vg_extent_size,vg_missing_pv_count --select "vg_name=$group"
	sr_emit out group "$told"
	# the names as the kernel has them
	table=$(sr_mktemp)
	ask pvs pv_name,pv_size,dev_size,vg_name
	printf '%s\n' "$told" | while read -r name rest; do
		[ -z "$name" ] || printf '%s %s\n' "$(disk_name "$name")" "$rest"
	done >"$table"
	sr_emit out pvs "$(cat "$table")"
	rm -f -- "$table"
	# by their place in the list
	i=0
	for path; do
		if disk_find "$path"; then
			sr_emit out "device_$i" "$dev $(($(cat "$sys/size") * 512))"
			sr_emit out "reason_$i" "$(disk_reason)"
		else
			sr_emit out "device_$i" "absent"
		fi
		i=$((i + 1))
	done
	;;
create | extend)
	n=$#
	for path; do
		disk_find "$path" || sr_fail "there is no device $path" precondition
		disk_must_be_empty
		set -- "$@" "$dev"
	done
	shift "$n"
	# without an answer lvm does not go on where it finds something after all
	if [ "$action" = create ]; then
		lvm vgcreate -q "$group" "$@" </dev/null >&2 3>&- || sr_fail "cannot make the volume group $group"
	else
		lvm vgextend -q "$group" "$@" </dev/null >&2 3>&- || sr_fail "cannot add to the volume group $group"
	fi
	disk_settle
	;;
grow)
	for path; do
		disk_find "$path" || sr_fail "there is no device $path" precondition
		lvm pvresize -q "$dev" </dev/null >&2 3>&- || sr_fail "cannot make the physical volume $dev larger"
	done
	;;
volume)
	ask vgs vg_extent_size,vg_extent_count,vg_free_count --select "vg_name=$group"
	sr_emit out group "$told"
	ask lvs lv_size --select "vg_name=$group && lv_name=$1"
	sr_emit out volume "$told"
	ask lvs lv_size --select "vg_name=$group && lv_name=$1.sidera-new"
	sr_emit out unfinished "$told"
	;;
add)
	lvm lvcreate -q -W n -Z y -n "$1.sidera-new" -l "$2" "$group" </dev/null >&2 3>&- || sr_fail "cannot make the volume $1"
	disk_settle
	finish "$1"
	;;
finish) finish "$1" ;;
enlarge)
	lvm lvextend -q -l "$2" "$group/$1" </dev/null >&2 3>&- || sr_fail "cannot make the volume $1 larger"
	;;
esac

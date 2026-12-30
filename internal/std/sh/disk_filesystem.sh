# disk_filesystem: ACTION DEVICE [TYPE [LABEL]]
# look reports the device, why it is not empty, and the file system on it.
# make TYPE LABEL makes one, if the device is empty.
# label TYPE LABEL gives it another label.
# grow TYPE makes it as large as its device.
action=$1
disk_ready
if ! disk_find "$2"; then
	[ "$action" != look ] || exit 0
	sr_fail "there is no device $2" precondition
fi
at=$(disk_mounts | sed 1q)
at=$(printf '%b' "$(printf '%s\n' "$at" | sed 's/\\\([0-7][0-7][0-7]\)/\\0\1/g')")

case $action in
look)
	disk_who
	sr_emit out mounted "$at"
	found=$(blkid -p -o export "$dev" 2>/dev/null) || true
	kind=$(printf '%s\n' "$found" | sed -n 's/^TYPE=//p')
	case $kind in
	ext4 | xfs | swap)
		sr_emit out type "$kind"
		sr_emit out uuid "$(blkid -p -o value -s UUID "$dev")"
		sr_emit out label "$(blkid -p -o value -s LABEL "$dev")"
		;;
	*)
		sr_emit out reason "$(disk_reason)"
		exit 0
		;;
	esac
	bytes=
	case $kind in
	ext4)
		! sr_have dumpe2fs || bytes=$(dumpe2fs -h "$dev" 2>/dev/null | awk '/^Block count:/ { n = $3 } /^Block size:/ { s = $3 } END { printf "%.0f", n * s }')
		;;
	xfs)
		if [ -n "$at" ] && sr_have xfs_growfs; then
			bytes=$(xfs_growfs -n "$at" 2>/dev/null | awk '/^data / { gsub(/[=,]/, " "); for (i = 1; i < NF; i++) { if ($i == "bsize") s = $(i + 1); if ($i == "blocks") n = $(i + 1) } printf "%.0f", n * s }')
		elif [ -z "$at" ] && sr_have xfs_db; then
			bytes=$(xfs_db -r -c 'sb 0' -c 'print dblocks blocksize' "$dev" 2>/dev/null | awk '{ v[$1] = $3 } END { printf "%.0f", v["dblocks"] * v["blocksize"] }')
		fi
		;;
	esac
	sr_emit out bytes "$bytes"
	;;
make)
	case $3 in
	ext4) sr_have mkfs.ext4 || sr_fail "mkfs.ext4 is not installed: install e2fsprogs" missing_tool ;;
	xfs) sr_have mkfs.xfs || sr_fail "mkfs.xfs is not installed: install xfsprogs" missing_tool ;;
	swap) sr_have mkswap || sr_missing mkswap ;;
	esac
	disk_lock
	disk_must_be_empty
	# none of these is told to go ahead whatever it finds
	case $3 in
	ext4) mkfs.ext4 -q ${4:+-L "$4"} "$dev" </dev/null >&2 3>&- ;;
	xfs) mkfs.xfs -q ${4:+-L "$4"} "$dev" </dev/null >&2 3>&- ;;
	swap) mkswap ${4:+-L "$4"} "$dev" </dev/null >&2 3>&- ;;
	esac || sr_fail "cannot make $3 on $dev"
	disk_settle
	;;
label)
	case $3 in
	ext4) e2label "$dev" "$4" >&2 3>&- ;;
	swap) swaplabel -L "$4" "$dev" >&2 3>&- ;;
	xfs)
		if [ -n "$at" ]; then
			xfs_io -c "label -s $4" "$at" >&2 3>&-
		else
			xfs_admin -L "$4" "$dev" >&2 3>&-
		fi
		;;
	esac || sr_fail "cannot change the label of $dev"
	! sr_have udevadm || udevadm trigger --settle "$dev" >&2 3>&- || true
	;;
grow)
	case $3 in
	ext4)
		sr_have resize2fs || sr_fail "resize2fs is not installed: install e2fsprogs, or on Alpine e2fsprogs-extra" missing_tool
		if [ -z "$at" ]; then
			disk_lock
			# resize2fs wants it; 1 is for errors that it corrected
			code=0
			e2fsck -f -p "$dev" </dev/null >&2 3>&- || code=$?
			[ "$code" -le 1 ] || sr_fail "the file system of $dev has errors: look at it with e2fsck" precondition
		fi
		resize2fs "$dev" >&2 3>&-
		;;
	xfs)
		[ -n "$at" ] || sr_fail "xfs grows only while it is mounted: mount $dev first" precondition
		xfs_growfs -d "$at" >&2 3>&-
		;;
	esac || sr_fail "cannot make the file system of $dev larger"
	;;
esac

# swap: ACTION SRC [OPTIONS]. SRC is as fstab has it: a device, UUID=... or LABEL=...
# look reports whether it is in use; on and off change that; reload tells systemd.
action=$1 src=$2
[ "$(sr_os)" = Linux ] || sr_fail "swap is for Linux" unsupported

# name PATH prints the one name of a device or a file
name() {
	if [ -b "$1" ]; then disk_name "$1"; else readlink -f -- "$1"; fi
}
# found prints the device
found() {
	case $src in
	UUID=* | LABEL=* | PARTUUID=* | PARTLABEL=*) name "$(findfs "$src" 2>/dev/null)" ;;
	*) name "$src" ;;
	esac
}
# used: the kernel swaps to it
used() {
	dev=$(found) || dev=
	[ -n "$dev" ] || return 1
	while read -r used _; do
		[ "$(name "$used")" != "$dev" ] || return 0
	done </proc/swaps
	return 1
}

case $action in
look)
	sr_emit out uid "$(id -u)"
	sr_emit out user "$(id -un)"
	if used; then sr_emit out on 1; fi
	;;
on)
	dev=$(found) || dev=
	[ -n "$dev" ] && [ -e "$dev" ] || sr_fail "there is no $src" precondition
	priority=$(printf '%s\n' "${3:-}" | tr , '\n' | sed -n 's/^pri=\(-\{0,1\}[0-9]\{1,5\}\)$/\1/p' | sed '$!d')
	swapon ${priority:+-p "$priority"} "$dev" >&2 3>&- || sr_fail "cannot swap to $src: disk.filesystem makes swap"
	;;
off)
	swapoff "$(found)" >&2 3>&- || sr_fail "cannot stop swapping to $src: the memory may be too small"
	;;
reload)
	if [ -d /run/systemd/system ] && sr_have systemctl; then
		systemctl daemon-reload >&2 3>&- || sr_warn "systemd did not read /etc/fstab again"
	fi
	;;
esac

# mount: ACTION PATH ARG... What is mounted at a path; fstab is written elsewhere.
# look ESCAPED SRC BIND reports it. ESCAPED is the path as /proc has it.
# mount SRC TYPE OPTIONS, and remount with the same.
# unmount
# verify LINE LENIENT judges a line of fstab, if the host can.
# reload tells systemd that fstab is another.
action=$1 path=$2
shift 2
os=$(sr_os)

# top prints the line of mountinfo of what is mounted there, the last one.
top() { SR_P=$1 awk '$5 == ENVIRON["SR_P"] { l = $0 } END { if (l != "") print l }' /proc/self/mountinfo; }
# device NAME prints the device that a name of fstab stands for.
device() {
	case $1 in
	UUID=* | LABEL=* | PARTUUID=* | PARTLABEL=*) findfs "$1" 2>/dev/null ;;
	/dev/*) readlink -f "$1" ;;
	esac
}
# same WANTED SOURCE BIND TYPE: WANTED is what is mounted.
same() {
	[ "${1%/}" != "${2%/}" ] || return 0
	case $4 in autofs | fuse | fuse.* | fuseblk) return 0 ;; esac # they give no source, or one of their own
	if [ "$3" = 1 ]; then
		[ -e "$1" ] && [ "$(stat -c %d:%i -- "$1")" = "$(stat -c %d:%i -- "$path")" ]
		return
	fi
	case $2 in
	/dev/loop*)
		loop=/sys/block/${2#/dev/}/loop/backing_file
		[ ! -r "$loop" ] || [ "$(cat "$loop")" != "$1" ] || return 0
		;;
	esac
	name=$(device "$1") || name=
	[ -n "$name" ] && [ "$(readlink -f "$name")" = "$(readlink -f "$2")" ]
}
# real: the path has no symbolic link in it, as the tables name the real one.
real() { [ "$(cd "$path" 2>/dev/null && pwd -P)" = "$path" ]; }
# there: something is mounted at the path.
there() {
	if [ "$os" = Linux ]; then
		[ -n "$(top "$(printf '%s\n' "$path" | sed 's/\\/\\134/g; s/ /\\040/g; s/	/\\011/g')")" ]
	else
		mount | grep -qF " on $path "
	fi
}

case $action in
look)
	sr_emit out os "$os"
	sr_emit out uid "$(id -u)"
	sr_emit out user "$(id -un)"
	if [ "$os" = Linux ]; then
		line=$(top "$1")
		sr_emit out mount "$line"
		if [ -n "$line" ]; then
			super=${line#* - }
			type=${super%% *} super=${super#* }
			if [ -n "$2" ] && same "$2" "${super%% *}" "$3" "$type"; then sr_emit out same 1; fi
			exit 0
		fi
	else
		all=$(mount)
		sr_emit out mount "$all"
		if printf '%s\n' "$all" | grep -qF "$2 on $path "; then sr_emit out same 1; fi
	fi
	if [ ! -e "$path" ] && [ ! -L "$path" ]; then
		sr_emit out kind absent
	elif [ ! -d "$path" ] || ! real; then
		sr_emit out kind other
	elif [ -n "$(ls -A "$path")" ]; then
		sr_emit out kind full
	else
		sr_emit out kind empty
	fi
	;;
mount)
	[ -d "$path" ] || sr_fail "there is no directory $path: file.directory makes it" precondition
	real || sr_fail "$path is reached through a symbolic link: name the directory itself" precondition
	sr_trusted_parent "$path"
	mount -t "$2" ${3:+-o "$3"} -- "$1" "$path" </dev/null >&2 3>&- || sr_fail "cannot mount $1 at $path"
	;;
remount)
	if [ "$os" = Linux ]; then
		mount -t "$2" -o "remount${3:+,$3}" -- "$1" "$path" </dev/null >&2 3>&-
	else
		mount -u -t "$2" -o "$3" -- "$1" "$path" </dev/null >&2 3>&-
	fi || sr_fail "cannot change the options of $path: unmount it first, with state = \"unmounted\""
	;;
unmount)
	n=0
	while there; do
		[ "$n" -lt 8 ] || sr_fail "$path is mounted again and again: something else does it"
		umount -- "$path" </dev/null >&2 3>&- || sr_fail "cannot unmount $path: a program may still use it"
		n=$((n + 1))
	done
	;;
verify)
	[ -d "$path" ] || sr_fail "there is no directory $path: file.directory makes it" precondition
	real || sr_fail "$path is reached through a symbolic link: name the directory itself" precondition
	if ! sr_have findmnt || ! findmnt --help 2>/dev/null | grep -q -e --verify; then exit 0; fi
	table=$(sr_mktemp) || sr_fail "cannot make a temporary file"
	trap 'rm -f -- "$table"' EXIT
	printf '%s\n' "$1" >"$table"
	if ! said=$(findmnt --verify --tab-file "$table" 2>&1); then
		said=$(printf '%s\n' "$said" | grep -F '[E]' | tr -s '[:space:]' ' ')
		[ "$2" = 1 ] || sr_fail "the line for $path does not work now, and could keep the host from starting:$said. With the option nofail it starts without" precondition
		sr_warn "the line for $path does not work now:$said"
	fi
	;;
reload)
	if [ -d /run/systemd/system ] && sr_have systemctl; then
		systemctl daemon-reload >&2 3>&- || sr_warn "systemd did not read /etc/fstab again"
	fi
	;;
esac

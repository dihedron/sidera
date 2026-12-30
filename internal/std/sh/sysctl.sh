# sysctl: ACTION FILE [KEY...|KEY VALUE...]. The parameters of the kernel. A KEY
# is a path below /proc/sys; the BSDs have dots where it has slashes. FILE is a
# name in /etc/sysctl.d.
# "look" reports the file that the next start reads, the others that it reads
# too, and each KEY as it is now. "set" sets each KEY to VALUE. "directory" makes
# that of the file.
action=$1 file=$2
shift 2
os=$(sr_os)
path=/etc/sysctl.conf
if [ "$os" = Linux ] && { [ -d /etc/sysctl.d ] || [ -d /run/systemd/system ]; }; then
	path=/etc/sysctl.d/$file
fi

# named KEY prints it as people write it.
named() { printf '%s\n' "$1" | tr './' '/.'; }
# there KEY: the kernel has it.
there() {
	if [ "$os" = Linux ]; then [ -f "/proc/sys/$1" ]; else [ -n "$(now "$1")" ]; fi
}
# now KEY prints its value.
now() {
	if [ "$os" = Linux ]; then cat "/proc/sys/$1"; else sysctl -n "$(named "$1")" 2>/dev/null; fi
}
# is KEY VALUE: it has the value, but for white space.
is() { [ "$(now "$1" | tr -s '[:space:]' ' ' | sed 's/^ //; s/ $//')" = "$(printf '%s\n' "$2" | tr -s '[:space:]' ' ' | sed 's/^ //; s/ $//')" ]; }
put() {
	if [ "$os" = Linux ]; then
		printf '%s\n' "$2" >"/proc/sys/$1"
	else
		sysctl -w "$(named "$1")=$2" >/dev/null # NetBSD needs the -w
	fi
}

if [ "$action" = directory ]; then
	mkdir -m 755 "${path%/*}" && sr_label "${path%/*}" "${path%/*}"
	exit 0
fi
if [ "$action" = look ]; then
	sr_emit out path "$path"
	[ -d "${path%/*}" ] || sr_emit out directory missing
	sr_emit out uid "$(id -u)"
	sr_emit out user "$(id -un)"
	if [ "$path" != /etc/sysctl.conf ]; then
		for f in /etc/sysctl.d/*.conf /run/sysctl.d/*.conf /usr/local/lib/sysctl.d/*.conf /usr/lib/sysctl.d/*.conf /lib/sysctl.d/*.conf; do
			[ -r "$f" ] && [ ! -d "$f" ] || continue
			sr_emit out file "$f
$(cat "$f")"
		done
		# systemd does not read it, unless a link in sysctl.d leads there
		if [ ! -d /run/systemd/system ] && [ -r /etc/sysctl.conf ]; then
			sr_emit out last "/etc/sysctl.conf
$(cat /etc/sysctl.conf)"
		fi
	fi
	for key; do
		state=set value=
		if ! there "$key"; then
			state=absent
		elif ! value=$(now "$key" 2>/dev/null); then
			state=hidden
		elif [ "$os" = Linux ] && ! (: >>"/proc/sys/$key") 2>/dev/null; then # test -w of BusyBox does not see a read-only mount
			state=fixed
		fi
		sr_emit out now "$key
$state
$value"
	done
	exit 0
fi

# Twice, as some change others: net.ipv4.ip_forward those of the interfaces.
for _ in 1 2; do
	n=$#
	while [ "$n" -gt 0 ]; do
		key=$1 value=$2
		shift 2
		set -- "$@" "$key" "$value"
		n=$((n - 2))
		there "$key" || sr_fail "the kernel has no parameter $(named "$key"): the module that brings it may not be loaded" precondition
		is "$key" "$value" || put "$key" "$value" || sr_fail "the kernel refuses $value for $(named "$key")" invalid_argument
	done
done
while [ "$#" -gt 0 ]; do
	is "$1" "$2" || sr_fail "$(named "$1") was set to $2, and the kernel made $(now "$1") of it: give that value, if it is what you want" precondition
	shift 2
done

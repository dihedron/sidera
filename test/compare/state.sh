# Lists the state of a host that the comparison looks at, one fact on a line,
# without what differs by itself: times, numbers of processes, random salts.
# Usage: state.sh PART...

# files DIR...: all that is below, with small contents
files() {
	for top; do
		[ -e "$top" ] && find "$top" -mindepth 1
	done | grep -v -e '/\.ansible\(/\|$\)' -e '^/tmp/systemd-private' -e '^/var/tmp/systemd-private' | LC_ALL=C sort | while IFS= read -r f; do
		if [ -L "$f" ]; then
			echo "link $f $(stat -c %U:%G "$f") -> $(readlink "$f")"
		elif [ -d "$f" ]; then
			echo "dir $f $(stat -c '%a %U:%G' "$f")"
		elif [ -f "$f" ]; then
			echo "file $f $(stat -c '%a %U:%G %s %h' "$f") $(sha256sum <"$f" | cut -c1-16)"
			[ "$(stat -c %s "$f")" -gt 2000 ] || od -An -c "$f" | sed 's/^/     /'
		else
			echo "other $f $(stat -c '%F %a %U:%G' "$f")"
		fi
	done
}

for part; do
	echo "== $part"
	case $part in
	files) files /srv /opt /tmp /var/tmp ;;
	users)
		sort /etc/passwd
		sort /etc/group
		# the password: none, locked, or its scheme; and how it ages, but for the
		# day of the last change
		awk -F: '{ p = $2; if (p ~ /^!*\$/) { n = split(p, a, "$"); p = a[1] "$" a[2] "$" a[n] } print "shadow", $1, p, $4, $5, $6, $7, $8, "." }' /etc/shadow | sort
		for d in /home/*; do
			[ "$d" = /home/deploy ] || [ ! -e "$d" ] || stat -c 'home %n %a %U:%G' "$d"
		done
		files /home/shop /home/other
		;;
	packages)
		if command -v dpkg-query >/dev/null; then
			dpkg-query -W -f '${Package} ${Version} ${db:Status-Abbrev}\n' | sort
		elif command -v rpm >/dev/null; then
			rpm -qa | sort
		else
			apk info -v 2>/dev/null | sort
		fi
		;;
	services)
		if command -v systemctl >/dev/null; then
			for s in lab other; do
				echo "$s $(systemctl is-active $s) $(systemctl is-enabled $s 2>/dev/null)"
			done
		else
			echo "lab $(rc-service lab status 2>&1 | tail -n 1) $(rc-update show default | grep -c lab)"
		fi
		;;
	*)
		echo "no part $part" >&2
		exit 2
		;;
	esac
done

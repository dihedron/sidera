# shellcheck shell=sh
# srlib: one vocabulary for scriptlets across distributions (spec section 10).
# The engine sends it ahead of every scriptlet. It needs the POSIX utilities
# of the target requirements only; anything else is tested first.
#
# Records go to file descriptor 3, the engine's end of standard output, so
# that they survive command substitution. A command that may leave a daemon
# behind must not inherit it: end it with 3>&-.

# sr__signals makes a signal an ordinary exit: dash and BusyBox do not run the
# trap on EXIT of a shell that a signal ends, and what it removes would stay. A
# subshell with a trap of its own calls it again.
sr__signals() {
	trap 'exit 129' HUP
	trap 'exit 130' INT
	trap 'exit 143' TERM
}
sr__signals

sr_have() { command -v "$1" >/dev/null 2>&1; }

# sr_os prints the kernel: Linux, FreeBSD, OpenBSD, NetBSD... For the tools that
# have one name and several meanings; test for any other tool instead.
sr_os() { uname -s; }

# sr__rec TYPE KEY VALUE: the length is in bytes, even if the scriptlet changed LC_ALL.
sr__rec() {
	sr__lc=${LC_ALL-}
	LC_ALL=C
	printf '@@SR:%s %s %s %d\n%s\n' "$SR_NONCE" "$1" "$2" "${#3}" "$3" >&3
	if [ -n "$sr__lc" ]; then LC_ALL=$sr__lc; else unset LC_ALL; fi
}

# sr_emit out KEY VALUE reports a result.
sr_emit() { sr__rec "$1" "$2" "$3"; }
sr_changed() { sr__rec changed - "${1:-true}"; }
sr_diff() { sr__rec diff - "$1"; }
sr_log() { sr__rec log - "$1"; }
sr_warn() { sr__rec warn - "$1"; }

# sr_fail MESSAGE [KIND] ends the scriptlet with an error.
sr_fail() {
	sr__rec fail "${2:-error}" "$1"
	case ${2:-error} in
	missing_tool) exit 3 ;;
	precondition) exit 4 ;;
	esac
	exit 1
}

sr_missing() { sr_fail "none of these tools is installed: $*" missing_tool; }

# sr_sha256 FILE prints the checksum.
sr_sha256() {
	if sr_have sha256sum; then
		set -- "$(sha256sum <"$1")"
	elif sr_have shasum; then
		set -- "$(shasum -a 256 <"$1")"
	elif sr_have openssl; then
		set -- "$(openssl dgst -sha256 -r <"$1")"
	elif sr_have busybox && busybox sha256sum </dev/null >/dev/null 2>&1; then
		set -- "$(busybox sha256sum <"$1")"
	elif sr_have sha256; then
		set -- "$(sha256 -q <"$1")"
	else
		sr_missing sha256sum shasum openssl busybox sha256
	fi
	[ -n "$1" ] || return 1
	printf '%s\n' "${1%%[ *]*}"
}

# sr_stat FILE prints "mode uid gid size", the mode in octal without a
# leading zero. It does not follow a symbolic link.
sr_stat() {
	if stat -c %a / >/dev/null 2>&1; then
		stat -c '%a %u %g %s' -- "$1"
	elif stat -f %Lp / >/dev/null 2>&1; then
		stat -f '%Mp%Lp %u %g %z' -- "$1" | sed 's/^0*\([0-7]\)/\1/'
	else
		# shellcheck disable=SC2012 # one known file, and only the first fields
		ls -ldn -- "$1" | awk '
			function bits(s, x, n) {
				n = 0
				if (substr(s, 1, 1) == "r") n += 4
				if (substr(s, 2, 1) == "w") n += 2
				if (index("xst", substr(s, 3, 1)) > 0) n += 1
				return n
			}
			{
				m = substr($1, 2, 9)
				s = 0
				if (index("sS", substr(m, 3, 1)) > 0) s += 4
				if (index("sS", substr(m, 6, 1)) > 0) s += 2
				if (index("tT", substr(m, 9, 1)) > 0) s += 1
				p = bits(substr(m, 1, 3)) bits(substr(m, 4, 3)) bits(substr(m, 7, 3))
				if (s > 0) p = s p
				sub(/^0+/, "", p)
				if (p == "") p = 0
				print p, $3, $4, $5
				exit
			}'
	fi
}

# sr_mktemp [-d] [DIR] makes a private file, or directory, and prints its path.
sr_mktemp() {
	sr__d=
	if [ "${1:-}" = -d ]; then
		sr__d=-d
		shift
	fi
	if sr_have mktemp; then
		# shellcheck disable=SC2086 # an option or nothing
		mktemp $sr__d "${1:-/tmp}/.sr.XXXXXXXXXX"
		return
	fi
	sr__t="${1:-/tmp}/.sr.$SR_NONCE.$$"
	sr__n=0
	while [ "$sr__n" -lt 100 ]; do
		if [ -n "$sr__d" ]; then
			(umask 077 && mkdir "$sr__t.$sr__n") 2>/dev/null
		else
			(umask 077 && set -C && : >"$sr__t.$sr__n") 2>/dev/null
		fi && {
			printf '%s\n' "$sr__t.$sr__n"
			return
		}
		sr__n=$((sr__n + 1))
	done
	return 1
}

# sr_readlink PATH prints what a symbolic link points to.
sr_readlink() {
	if sr_have readlink; then
		readlink -- "$1"
	else
		# shellcheck disable=SC2012 # one known link
		ls -ld -- "$1" | sed 's/^.* -> //'
	fi
}

# sr__untrusted DIR: somebody else could change what is in DIR while root works
# there, and lead it to another file.
sr__untrusted() {
	sr_fail "untrusted directory $1: another account can change what is in it. Give _become the name of the account that the files belong to, instead of True" precondition
}

# sr_trusted_parent PATH [OWNER [new]] refuses to let root change PATH, and give
# it to OWNER, if another account can change its directory or one above it.
# It walks from the root down, and follows the links that root made. A group of
# the system (a number below 1000, but for 100, the "users" of some systems) may
# have the right to write: /var/log of Ubuntu belongs to syslog. The "users" of
# OpenBSD is 10.
#
# In a sticky directory, such as /tmp, nobody else can touch what belongs to
# root. With "new", PATH is made there, replaced in one step, or removed;
# without it, PATH must be there already.
sr_trusted_parent() {
	sr__uid=$(id -u) || sr_fail "cannot determine the user"
	[ "$sr__uid" = 0 ] || return 0
	case $1 in
	/*) sr__rest=${1#/} ;;
	*) sr_fail "$1: want an absolute path" precondition ;;
	esac
	sr__dir='' sr__sticky='' sr__links=0
	while [ "${sr__rest#*/}" != "$sr__rest" ]; do
		sr__part=${sr__rest%%/*}
		sr__rest=${sr__rest#*/}
		case $sr__part in
		'' | .) continue ;;
		..) sr__next=${sr__dir%/*} ;;
		*) sr__next=$sr__dir/$sr__part ;;
		esac
		if [ -z "$sr__next" ]; then
			sr__dir='' sr__sticky=''
			continue
		fi
		if [ ! -e "$sr__next" ] && [ ! -L "$sr__next" ]; then
			# somebody else may make it first
			[ -z "$sr__sticky" ] || sr__untrusted "$sr__dir"
			sr__dir=$sr__next
			continue
		fi
		sr__info=$(sr_stat "$sr__next") || sr_fail "cannot inspect $sr__next"
		sr__mode=${sr__info%% *} sr__info=${sr__info#* }
		sr__owner=${sr__info%% *} sr__info=${sr__info#* }
		sr__group=${sr__info%% *}
		case "$sr__mode$sr__owner$sr__group" in
		'' | *[!0-9]*) sr_fail "cannot inspect $sr__next" ;;
		esac
		[ "$sr__owner" = 0 ] || sr__untrusted "$sr__next"
		if [ -L "$sr__next" ]; then
			sr__links=$((sr__links + 1))
			[ "$sr__links" -le 40 ] || sr_fail "too many symbolic links in $1" precondition
			sr__next=$(sr_readlink "$sr__next") || sr_fail "cannot inspect $1"
			case $sr__next in
			/*) sr__dir='' sr__sticky='' ;;
			esac
			sr__rest=$sr__next/$sr__rest
			continue
		fi
		sr__dir=$sr__next sr__sticky=''
		if [ "$((0$sr__mode & 022))" != 0 ]; then
			if [ "$((0$sr__mode & 01000))" != 0 ]; then
				sr__sticky=1
			elif [ "$((0$sr__mode & 02))" != 0 ] || [ "$sr__group" -ge 1000 ] || [ "$sr__group" = 100 ] ||
				{ [ "$sr__group" = 10 ] && [ "$(sr_os)" = OpenBSD ]; }; then
				sr__untrusted "$sr__dir"
			fi
		fi
	done
	[ -n "$sr__sticky" ] || return 0
	case $sr__rest in
	'' | . | ..) sr__untrusted "$sr__dir" ;;
	esac
	# once it belongs to somebody else, that account can replace it
	case ${2:-} in
	'' | :* | 0 | 0:* | root | root:*) ;;
	*) sr__untrusted "$sr__dir" ;;
	esac
	[ "${3:-}" != new ] || return 0
	sr__info=$(sr_stat "$sr__dir/$sr__rest" 2>/dev/null) || sr__untrusted "$sr__dir"
	sr__info=${sr__info#* }
	[ "${sr__info%% *}" = 0 ] || sr__untrusted "$sr__dir"
}

# sr_dirname PATH prints the directory a file is in.
sr_dirname() {
	case $1 in
	*/*)
		sr__p=${1%/*}
		printf '%s\n' "${sr__p:-/}"
		;;
	*) echo . ;;
	esac
}

# sr_label FILE PATH gives FILE the SELinux label that PATH has, or that the
# policy wants there if nothing has it yet. Elsewhere it does nothing.
sr_label() {
	if ! sr_have selinuxenabled || ! selinuxenabled; then
		return 0
	fi
	if [ "$1" != "$2" ] && [ -e "$2" ]; then
		chcon --reference="$2" -- "$1" >&2 || sr_warn "cannot keep the SELinux label of $2"
	elif ! sr__l=$(matchpathcon -n "$2") || { [ "$sr__l" != "<<none>>" ] && ! chcon -- "$sr__l" "$1" >&2; }; then
		sr_warn "cannot set the SELinux label of $2"
	fi
}

# sr_replace NEW PATH puts NEW in the place of PATH, in one step. A file keeps
# the label of where it was made, so it is set first.
sr_replace() {
	sr_label "$1" "$2"
	mv -f -- "$1" "$2"
}

# sr_write_atomic PATH MODE [OWNER [SHA256]] replaces a file with standard
# input; readers see the old content or the new one. With a checksum, what
# arrived must match it. It is a subshell, whose trap is not the caller's.
sr_write_atomic() (
	sr_trusted_parent "$1" "${3:-}" new
	if [ -d "$1" ]; then
		sr_fail "$1 is a directory" precondition
	fi
	sr__w=
	trap '[ -z "$sr__w" ] || rm -f -- "$sr__w"' EXIT
	sr__signals
	sr__w=$(sr_mktemp "$(sr_dirname "$1")") || sr_fail "cannot write in the directory of $1"
	if ! { cat >"$sr__w" &&
		{ [ -z "${4:-}" ] || [ "$(sr_sha256 "$sr__w")" = "$4" ]; } &&
		{ [ -z "${3:-}" ] || chown -- "$3" "$sr__w"; } &&
		chmod -- "$2" "$sr__w" &&
		sr_replace "$sr__w" "$1"; }; then
		sr_fail "cannot write $1"
	fi
)

# sr_fetch URL DEST [SHA256] downloads a file. The caller compares the checksum.
# Without one, only HTTPS vouches for the content, and only curl can refuse a
# redirect from HTTPS to HTTP.
sr_fetch() {
	sr__redir='=http,https'
	case $1 in
	[Hh][Tt][Tt][Pp][Ss]:*)
		[ -n "${3:-}" ] || sr_have curl || sr_missing curl
		sr__redir='=https'
		;;
	esac
	if sr_have curl; then
		curl -fsSLg --proto '=http,https' --proto-redir "$sr__redir" -o "$2" -- "$1"
	elif sr_have wget; then
		wget -q -O "$2" -- "$1"
	elif sr_have busybox && busybox wget --help >/dev/null 2>&1; then
		busybox wget -q -O "$2" -- "$1"
	elif sr_have fetch; then # FreeBSD
		fetch -q -o "$2" "$1"
	elif [ "$(sr_os)" = OpenBSD ] || [ "$(sr_os)" = NetBSD ]; then
		ftp -V -o "$2" "$1" # elsewhere it may know FTP only
	else
		sr_missing curl wget
	fi
}

# sr_service NAME ACTION: start, stop, restart, reload or status.
sr_service() {
	# "one": a service that is not enabled can be started too, as with systemd
	case $(sr_os) in
	FreeBSD)
		service "$1" "one$2" 3>&-
		return
		;;
	NetBSD)
		"/etc/rc.d/$1" "one$2" 3>&-
		return
		;;
	OpenBSD)
		case $2 in
		status) rcctl check "$1" 3>&- ;;
		start | restart) rcctl -f "$2" "$1" 3>&- ;;
		*) rcctl "$2" "$1" 3>&- ;;
		esac
		return
		;;
	esac
	if [ -d /run/systemd/system ] && sr_have systemctl; then
		systemctl "$2" -- "$1" 3>&-
	elif sr_have rc-service; then
		rc-service -- "$1" "$2" 3>&-
	elif sr_have service; then
		service "$1" "$2" 3>&-
	elif [ -x "/etc/init.d/$1" ]; then
		"/etc/init.d/$1" "$2" 3>&-
	elif sr_have sv; then
		case $2 in
		reload) sv hup "$1" 3>&- ;;
		*) sv "$2" "$1" 3>&- ;;
		esac
	else
		sr_missing systemctl rc-service service sv
	fi
}

# sr_pkg_manager prints the name of the package manager.
sr_pkg_manager() {
	case $(sr_os) in
	FreeBSD) echo pkg && return ;;
	OpenBSD) echo pkg_add && return ;;
	NetBSD) echo pkgin && return ;;
	esac
	for sr__m in apt-get dnf yum apk zypper pacman; do
		if sr_have "$sr__m"; then
			echo "$sr__m"
			return
		fi
	done
	sr_missing apt-get dnf yum apk zypper pacman
}

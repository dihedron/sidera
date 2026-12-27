# keep_out: nobody but root can change the tree at $path any more, so that rm
# does not meet a link where it saw a directory. A directory is closed before
# what is in it is read. GNU rm is safe by itself, the one of BusyBox is not.
keep_out() {
	[ "$(id -u)" = 0 ] || return 0
	[ -e "$path" ] || [ -L "$path" ] || return 0
	case $(rm --version 2>/dev/null) in
	*GNU*) return 0 ;;
	esac
	sr_have find || sr_missing find
	# first the top: in /tmp its owner can still replace it
	chown -h -- 0 "$path" || sr_fail "cannot take $path over to remove it"
	if [ -L "$path" ] || [ ! -d "$path" ]; then
		return 0
	fi
	find "$path" -type d -exec chown -h -- 0 {} \; -exec chmod -- 700 {} \; ||
		sr_fail "cannot take $path over to remove it"
}

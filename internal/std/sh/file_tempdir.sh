# file_tempdir: DIR [BYTES]. Makes the private directory DIR, whose name nobody
# can guess, or takes the one that this call made before it was cut short.
if [ -n "${2:-}" ]; then
	sr_have df || sr_missing df
	df -Pk /tmp | awk -v bytes="$2" 'NR == 2 { ok = ($4 * 1024 >= bytes) } END { exit !ok }' ||
		sr_fail "cannot confirm enough space in /tmp for the archive" precondition
fi
if ! why=$(umask 077 && mkdir -- "$1" 2>&1); then
	if [ -L "$1" ] || [ ! -d "$1" ]; then
		sr_fail "cannot make $1: $why"
	fi
	owner=$(sr_stat "$1") || sr_fail "cannot inspect $1"
	owner=${owner#* }
	[ "${owner%% *}" = "$(id -u)" ] || sr_fail "$1 belongs to another user" precondition
fi

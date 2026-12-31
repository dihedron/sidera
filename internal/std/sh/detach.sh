# detach: DIR SECONDS KEEP AGAIN STDIN, then the arguments of sr__body, which is
# the script of the course. Starts it apart from the connection, or finds it if
# this call started it before it was cut short. detach_wait has the rest.
#
# AGAIN is 1 when a part of the run that was cut short may have made this call:
# then a directory that is not there means that nobody knows what became of the
# command, and it does not start. It is 2 when this call has just tried. With 0,
# a directory is from a call that a person said to begin again: if its command
# is gone, another starts. KEEP is how many bytes of each output are kept.
sr__dir=$1 sr__limit=$2 sr__keep=$3 sr__again=$4 sr__stdin=$5
shift 5
# a connection that is cut now must not leave half of it
trap '' HUP INT TERM
if ! sr__why=$(umask 077 && mkdir -- "$sr__dir" 2>&1); then
	if [ -L "$sr__dir" ] || [ ! -d "$sr__dir" ]; then
		sr_fail "cannot make $sr__dir: $sr__why"
	fi
	sr__owner=$(sr_stat "$sr__dir") || sr_fail "cannot inspect $sr__dir"
	sr__owner=${sr__owner#* }
	[ "${sr__owner%% *}" = "$(id -u)" ] || sr_fail "$sr__dir belongs to another user" precondition
	if [ "$sr__again" != 0 ] || [ -e "$sr__dir/rc" ] || sr__lives "$sr__dir"; then
		sr_emit out state found
		exit 0
	fi
	rm -rf -- "$sr__dir"
	(umask 077 && mkdir -- "$sr__dir")
fi
if [ "$sr__again" = 1 ]; then
	rmdir -- "$sr__dir"
	sr_emit out state lost
	exit 0
fi
sr__pgid=$(sr__group "$$") && [ -n "$sr__pgid" ] || {
	rmdir -- "$sr__dir"
	sr_fail "cannot tell the group of a process, so a command could not be ended" missing_tool
}
if [ "$sr__stdin" = 1 ]; then (umask 077 && cat >"$sr__dir/in"); else : >"$sr__dir/in"; fi

# sr__first FILE keeps the beginning of its input, and reads all of it, so that
# the command never waits for a reader, nor loses it. The head of OpenBSD has no
# -c; dd with larger blocks would count the short reads of a pipe as whole ones.
sr__first() {
	if [ "$(echo xx | head -c 1 2>/dev/null)" = x ]; then
		head -c "$sr__keep" >"$1" || :
	else
		dd bs=1 count="$sr__keep" >"$1" 2>/dev/null || :
	fi
	cat >/dev/null
}

# sr__command runs the script as it would run attached. It is in a subshell,
# which waits for another: what comes after "||" would not stop at an error.
sr__command() {
	(
		# exec, as BusyBox takes back other redirections before a trap on EXIT
		exec <"$sr__dir/in" 3>/dev/null 4>&-
		sr__signals
		trap '' HUP
		# there is no engine at the other end of descriptor 3
		# shellcheck disable=SC2329 # sr_fail and the others call it
		sr__rec() {
			case $1 in
			fail) printf '%s' "$2" >"$sr__dir/fail.kind" && printf '%s' "$3" >"$sr__dir/fail" ;;
			log | warn) printf '%s\n' "$3" >&2 ;;
			esac
		}
		sr__body "$@"
	) &
	sr__rc=0
	wait "$!" || sr__rc=$?
	echo "$sr__rc" >"$sr__dir/rc.new"
	mv -f -- "$sr__dir/rc.new" "$sr__dir/rc"
}
(
	{ (exec 2>&1 >&4 && sr__command "$@") | sr__first "$sr__dir/err"; } 4>&1 | sr__first "$sr__dir/out"
	: >"$sr__dir/all"
) </dev/null >/dev/null 2>&1 3>&- &
sr__pid=$!
echo "$sr__pid $sr__pgid $(sr__born "$sr__pid")" >"$sr__dir/pid.new"
mv -f -- "$sr__dir/pid.new" "$sr__dir/pid"
# its limit is kept here, so that a command that nobody comes back to ends too
(
	sr__n=0
	while [ "$sr__n" -lt "$sr__limit" ]; do
		[ ! -e "$sr__dir/rc" ] && [ -d "$sr__dir" ] || exit 0
		sleep 1
		sr__n=$((sr__n + 1))
	done
	: >"$sr__dir/late"
	sr__stop "$sr__dir"
) </dev/null >/dev/null 2>&1 3>&- &
sr_emit out state started

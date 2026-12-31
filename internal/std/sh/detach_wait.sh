# detach_wait: DIR SECONDS. Waits for the end of a detached command, that long
# at most, and says what became of it: running, lost, late, or over, with its
# outputs and its exit code. The directory stays until detach_end: this answer
# may get lost on its way.
[ -d "$1" ] || {
	sr_emit out state lost
	exit 0
}
n=0
while [ ! -e "$1/rc" ]; do
	if ! sr__lives "$1" && [ ! -e "$1/rc" ]; then
		# it may be about to say who it is
		if [ ! -s "$1/pid" ] && [ "$n" -lt 5 ]; then :; elif [ -e "$1/late" ]; then
			sr_emit out state late
			exit 0
		else
			sr_emit out state lost
			exit 0
		fi
	fi
	if [ "$n" -ge "$2" ]; then
		sr_emit out state running
		exit 0
	fi
	sleep 1
	n=$((n + 1))
done
if [ -e "$1/late" ]; then
	sr_emit out state late
	exit 0
fi
# what it left running may hold its outputs open for ever
n=0
while [ ! -e "$1/all" ] && [ "$n" -lt 2 ]; do
	sleep 1
	n=$((n + 1))
done
sr_emit out state over
cat -- "$1/out"
cat -- "$1/err" >&2
if [ -e "$1/fail" ]; then
	sr__rec fail "$(cat -- "$1/fail.kind")" "$(cat -- "$1/fail")"
fi
(exit "$(cat -- "$1/rc")")

# lease_take: RUN_ID CONTROLLER SECONDS DIR. Takes or renews the lease of this
# host (spec section 10). The clock is the target's, for every controller.
#
# DIR/holder says who has the lease and until when. Whoever wants a lease that
# is free or expired must first make DIR/next.EXPIRY.RUN, named after the
# holder it replaces: the shell creates it or fails (noclobber), so one
# controller gets each succession. Not mkdir: the one of uutils, in Ubuntu
# 26.04, tells several callers at once that they made the same directory.
#
# All of it happens inside DIR, whatever is at that path by then: a release
# moves DIR away and empties it, and a claim can still succeed in what is left.
# So the last step is to see that this DIR is the one in place.
# A cancelled call terminates its script: this one ends in a moment, and half of
# it would keep every run off the host.
trap '' HUP INT TERM
dir=$4
now=$(date +%s)

# holder: "EXPIRY RUN CONTROLLER"; none reads as one that expired long ago
read_holder() {
	expires=0 run=none who=nobody
	if [ -f holder ] && [ ! -L holder ]; then
		IFS=' ' read -r expires run who <holder || :
	fi
	case $expires in
	'' | *[!0-9]* | ????????????*) expires=0 ;;
	esac
	case $run$who in
	'' | *[!A-Za-z0-9@._-]*) run=unknown who=unknown ;;
	esac
}

# inode PATH: which directory it is; the one this shell is in cannot be reused
# shellcheck disable=SC2012 # one known directory
inode() { ls -di -- "$1" 2>/dev/null | awk '{ print $1 }'; }

busy() { sr_fail "another controller is taking the lease; if none is, remove $dir" host_leased; }

write_holder() {
	{ printf '%s %s %s\n' "$((now + $3))" "$1" "$2" >holder.new && mv -f -- holder.new holder; } 2>/dev/null || busy
	[ "$(inode "$dir/.")" = "$(inode .)" ] || busy
}

foreign="the lease cannot be taken: $dir belongs to another user; remove it if no run uses it"
mkdir -m 755 "$dir" 2>/dev/null || :
if [ -L "$dir" ]; then
	sr_fail "$foreign" host_leased
fi
if ! cd -- "$dir" 2>/dev/null; then
	[ ! -e "$dir" ] || sr_fail "$foreign" host_leased
	busy
fi
read_holder
if [ "$run" != "$1" ] && [ "$expires" -gt "$now" ]; then
	sr_fail "leased by run $run of $who for another $((expires - now)) seconds" host_leased
fi
# Never write in a directory that another user made: its files may be links.
if [ "$(sr_stat . | cut -d ' ' -f 2)" != "$(id -u)" ]; then
	sr_fail "$foreign" host_leased
fi
# Renewal; one that comes too late competes with the others.
if [ "$run" = "$1" ] && [ "$expires" -gt "$((now + 10))" ]; then
	write_holder "$@"
	sr_emit out state renewed
	exit 0
fi
old="$expires $run"
claim="next.$expires.$run"
if ! (set -C && : >"$claim") 2>/dev/null; then
	busy
fi
# it may have changed hands since it was read
was=$who
read_holder
if [ "$expires $run" != "$old" ]; then
	rm -f -- "$claim" 2>/dev/null || :
	sr_fail "leased by run $run of $who" host_leased
fi
write_holder "$@"
if [ "$run" = none ] || [ "$run" = "$1" ]; then
	sr_emit out state taken
else
	sr_emit out state expired
	sr_emit out holder "$run of $was"
fi

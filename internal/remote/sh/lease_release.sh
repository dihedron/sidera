# lease_release: RUN_ID DIR. Removes the lease if it is still this run's: one
# that has expired may be changing hands.
# A cancelled call terminates its script: this one ends in a moment, and half of
# it would stay on the host.
trap '' HUP INT TERM
dir=$2
if [ ! -d "$dir" ] || [ -L "$dir" ]; then
	exit 0
fi
if [ "$(sr_stat "$dir" | cut -d ' ' -f 2)" != "$(id -u)" ]; then
	exit 0
fi
if [ -f "$dir/holder" ] && [ ! -L "$dir/holder" ]; then
	expires=0 run=
	IFS=' ' read -r expires run _ <"$dir/holder" || :
	case $expires in
	'' | *[!0-9]* | ????????????*) expires=0 ;;
	esac
	if [ "$run" = "$1" ] && [ "$expires" -gt "$(date +%s)" ]; then
		# in one step, so that nobody sees half of it; gone, it was released
		# by another connection of this run to the same host
		mv -- "$dir" "$dir.$SR_NONCE" 2>/dev/null || exit 0
		# somebody who still wants it may be writing in there
		for _ in 1 2 3 4 5; do
			! rm -rf -- "$dir.$SR_NONCE" 2>/dev/null || break
		done
	fi
fi

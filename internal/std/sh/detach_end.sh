# detach_end: DIR. At the end of the run: ends the command if it still runs,
# and removes what the call left.
[ -d "$1" ] && [ ! -L "$1" ] || exit 0
[ -e "$1/rc" ] || sr__stop "$1"
rm -rf -- "$1"

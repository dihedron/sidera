# file_tree: ACTION PATH MODE DIR_MODE OWNER GROUP. The modes and the owners of
# a directory and what is in it; an empty argument leaves what there is. "look"
# gives the paths that differ, "set" changes them. Symbolic links are left as
# they are, and other file systems below the directory are not entered.
#
# Whoever can write in the tree could put a link to /etc in the place of a
# directory, just before root changes what is in it. So root first takes the
# directories over from the top, each before what is in it is read, and nobody
# else can write in them. It hands them back from the bottom, when everything
# below is done.
action=$1 path=$2 mode=$3 dir_mode=$4 owner=$5 group=$6
records='' cannot="cannot change the tree at $path"

sr_have find || sr_missing find
real=$(cd -P -- "$path" && pwd -P) || sr_fail "cannot enter $path"
# bash says //etc for a path through a link to /
while [ "$real" != "${real#//}" ]; do real=${real#/}; done
case $real in
/*/*) ;;
*) sr_fail "$path: recurse changes neither the root directory nor one directly below it" precondition ;;
esac

# known user|group NAME: the simulation may meet one that is not made yet.
known() { find / -prune "-$1" "$2" >/dev/null 2>&1; }

# differing [EXPRESSION] prints the paths that differ, each ended by a NUL.
differing() {
	set -- "$@" '(' -name ''
	[ -z "$mode" ] || set -- "$@" -o -type f ! -perm "$mode"
	[ -z "$dir_mode" ] || set -- "$@" -o -type d ! -perm "$dir_mode"
	if [ -n "$owner" ]; then
		if known user "$owner"; then set -- "$@" -o ! -user "$owner"; else set -- "$@" -o -name '*'; fi
	fi
	if [ -n "$group" ]; then
		if known group "$group"; then set -- "$@" -o ! -group "$group"; else set -- "$@" -o -name '*'; fi
	fi
	# the find of the BSDs ends when a directory vanishes; what it has printed
	# until then is enough to know that something differs
	if find / -prune -print0 >/dev/null 2>&1; then
		find "$path" -xdev ! -type l "$@" ')' -print0
	else
		find "$path" -xdev ! -type l "$@" ')' -exec printf '%s\0' {} +
	fi
}

# some [EXPRESSION] prints the first 20 of them, one on a line, and their
# number; a newline in a name becomes \001. An empty name says that find failed:
# in a tree that others change, that matters only if nothing differs, because
# the change itself looks again when nobody else can write there.
some() {
	{ differing "$@" || printf '\0'; } | tr '\0\n' '\n\001' |
		awk '$0 == "" { bad = 1; next } ++n <= 20 { print } END { print bad && !n ? "failed" : n + 0 }'
}

# theirs EXPRESSION: for the directories that others may write in.
theirs() { find "$path" -xdev -type d '(' ! -user 0 -o -perm -020 -o -perm -002 ')' "$@"; }

# take_over records what each directory is, by its number: names may have
# newlines. What find runs cannot call the functions here.
take_over() {
	if stat -c %a / >/dev/null 2>&1; then
		opt=-c format='%d.%i %a %u:%g'
	elif stat -f %Lp / >/dev/null 2>&1; then
		opt=-f format='%d.%i %Mp%Lp %u:%g'
	else
		sr_missing stat
	fi
	records=$(sr_mktemp -d) || sr_fail "cannot make a temporary directory"
	trap 'rm -rf -- "${records:?}"' EXIT
	trap '' HUP INT TERM # half a tree handed back is worse than a late end
	# A rename that was allowed just before a directory was closed may land after
	# that (UFS makes it wait for a lock), and bring one that is still open.
	passes=0
	while
		# shellcheck disable=SC2016 # for the other sh
		find "$path" -xdev -type d -exec sh -c '
			is=$(stat "$2" "$3" -- "$4") && { [ -e "$1/${is%% *}" ] || printf "%s\n" "${is#* }" >"$1/${is%% *}"; } &&
				chown -h -- 0 "$4" && chmod -- go-w "$4" || : >"$1/failed"
		' sh "$records" "$opt" "$format" {} \; || : >"$records/failed"
		[ -n "$(theirs -print | sed -n 1p)" ]
	do
		passes=$((passes + 1))
		[ "$passes" -lt 10 ] || give_up "$cannot: others keep changing it"
		sleep 1
	done
}

# hand_back DIR_MODE OWNER GROUP
hand_back() {
	[ -n "$records" ] || return 0
	# shellcheck disable=SC2016 # for the other sh
	find "$path" -xdev -depth -type d -exec sh -c '
		is=$(stat "$2" "$3" -- "$7") && [ -e "$1/${is%% *}" ] && read -r mode owner <"$1/${is%% *}" || { : >"$1/late"; exit; }
		[ -z "$5" ] || owner=$5:${owner#*:}
		[ -z "$6" ] || owner=${owner%%:*}:$6
		chown -h -- "$owner" "$7" && chmod -- "0000${4:-$mode}" "$7" || : >"$1/failed"
	' sh "$records" "$opt" "$format" "$1" "$2" "$3" {} \; || : >"$records/failed"
}

give_up() {
	hand_back '' '' ''
	sr_fail "$@"
}

# files EXPRESSION -exec COMMAND: for whatever is neither a directory nor a link.
# Root does not enter a directory that came after the others were taken over.
files() {
	if [ -n "$records" ]; then
		theirs -prune -o ! -type d ! -type l "$@" {} +
	else
		find "$path" -xdev ! -type d ! -type l "$@" {} +
	fi
}

if [ "$action" = look ]; then
	sr_emit out paths "$(some)"
	exit 0
fi

[ -z "$owner" ] || known user "$owner" || sr_fail "there is no user $owner"
[ -z "$group" ] || known group "$group" || sr_fail "there is no group $group"
if [ "$(id -u)" = 0 ]; then
	sr_trusted_parent "$path" "$owner"
	shared=$(theirs -print | sed -n 1p)
	take_over
	[ ! -e "$records/failed" ] || give_up "$cannot"
	# another name of a file of root may be here, and give it away
	if [ -n "$shared" ]; then
		linked=$(some -type f -links +1)
		[ "$linked" != failed ] || give_up "$cannot"
		[ "$linked" = 0 ] || give_up "$(printf '%s\n' "$linked" | sed -n 1p) has another name, maybe outside $path: another account could have put it there, so that recurse does not change it" precondition
	fi
fi
# the same late rename may put a link in the place of a file
case $(sr_os) in
*BSD) no_follow=-h ;;
*) no_follow='' ;;
esac
# the modes come last, because chown clears setuid bits
[ -z "$group" ] || files ! -group "$group" -exec chgrp -h -- "$group" || give_up "$cannot"
[ -z "$owner" ] || files ! -user "$owner" -exec chown -h -- "$owner" || give_up "$cannot"
[ -z "$mode" ] || files -type f ! -perm "$mode" -exec chmod ${no_follow:+"$no_follow"} -- "0000$mode" || give_up "$cannot"
if [ -n "$records" ]; then
	hand_back "$dir_mode" "$owner" "$group"
	[ ! -e "$records/failed" ] || sr_fail "$cannot: some of its directories may belong to root now"
	[ ! -e "$records/late" ] || sr_fail "$path: another account changed the tree meanwhile: run it again" concurrent_modification
	exit 0
fi
[ -z "$group" ] || find "$path" -xdev -depth -type d ! -group "$group" -exec chgrp -h -- "$group" {} + || sr_fail "$cannot"
[ -z "$owner" ] || find "$path" -xdev -depth -type d ! -user "$owner" -exec chown -h -- "$owner" {} + || sr_fail "$cannot"
[ -z "$dir_mode" ] || find "$path" -xdev -depth -type d ! -perm "$dir_mode" -exec chmod -- "0000$dir_mode" {} + || sr_fail "$cannot"

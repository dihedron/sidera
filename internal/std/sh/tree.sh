# tree: ACTION DEST STAGE MODE DIR_MODE OWNER GROUP DELETE. Makes the directory
# DEST the same as one of the project. An empty MODE, DIR_MODE, OWNER or GROUP
# leaves what there is.
#
# "begin" makes DEST, and in it the private directory STAGE for the archive of
# the files. Within DEST and not next to it, whoever may write there may do so,
# and the files need not move between file systems.
#
# "look" and "set" read the manifest from standard input. Each line is KIND MODE
# SHA256 PATH: d or f, the mode of a new one, the checksum or "-", and the path
# from "." on. The names have no control characters and no backslashes. "look"
# prints what differs, by the number of the line:
#	n LINE			not there
#	c LINE MODE UID GID	another content; what the old file has
#	a LINE			another mode or owner
#	x PATH			to be removed: the first 20
#	X COUNT			how many of these there are
# "set" looks again, and makes the changes with the files of STAGE/archive.
action=$1 dest=$2 stage=$3 mode=$4 dir_mode=$5 owner=$6 group=$7 delete=$8
LC_ALL=C
export LC_ALL

[ ! -L "$dest" ] || sr_fail "$dest is a symbolic link: name the directory itself" precondition
[ ! -e "$dest" ] || [ -d "$dest" ] || sr_fail "$dest is not a directory" precondition

# number user|group NAME prints its number; "?" if there is none yet, which a
# simulation may meet.
number() {
	case $2 in
	'' | *[!0-9]*) ;;
	*) printf '%s\n' "$2" && return ;;
	esac
	db=passwd
	[ "$1" = user ] || db=group
	if sr_have getent; then line=$(getent "$db" "$2") || line=; else line=$(k=$2 awk -F: '$1 == ENVIRON["k"] { print; exit }' "/etc/$db"); fi
	if [ -n "$line" ]; then
		printf '%s\n' "$line" | cut -d : -f 3
	else
		[ "$action" = look ] || sr_fail "there is no $1 $2" precondition
		echo '?'
	fi
}
uid='' gid=''
if [ -n "$owner" ]; then uid=$(number user "$owner") || exit; fi
if [ -n "$group" ]; then gid=$(number group "$group") || exit; fi
own=$owner${group:+:$group}

# people GID: whether the members of the group are no accounts of the system,
# by the rule of sr_trusted_parent.
people() { [ "$1" = '?' ] || [ "$1" -ge 1000 ] || [ "$1" = 100 ] || { [ "$1" = 10 ] && [ "$(sr_os)" = OpenBSD ]; }; }

# Root works in no directory that others can change, so it makes none either: a
# second run would refuse it.
root=
if [ "$(id -u)" = 0 ]; then
	root=1
	[ "${uid:-0}" = 0 ] || sr_fail "root would write in directories of $owner, who could lead it elsewhere with a link: make $dest with file.directory, and call this with _become = \"$owner\" and no owner" precondition
	if [ -n "$dir_mode" ] && { [ "$((0$dir_mode & 02))" != 0 ] || { [ "$((0$dir_mode & 020))" != 0 ] && people "${gid:-0}"; }; }; then
		sr_fail "dir_mode $dir_mode would let other accounts change the directories in which root writes" precondition
	fi
	if [ -e "$dest" ]; then sr_trusted_parent "$dest/."; else sr_trusted_parent "$dest" "" new; fi
fi

if [ "$action" = begin ]; then
	if [ ! -e "$dest" ]; then
		mkdir -m 755 -- "$dest" || sr_fail "cannot make $dest"
		sr_label "$dest" "$dest"
	fi
	rm -rf -- "${dest:?}/${stage:?}"
	mkdir -m 700 -- "$dest/$stage" || sr_fail "cannot write in $dest"
	exit 0
fi

work=$(sr_mktemp -d) || sr_fail "cannot make a temporary directory"
if [ "$action" = set ]; then
	trap 'rm -rf -- "${work:?}" "${dest:?}/${stage:?}"' EXIT
else
	trap 'rm -rf -- "${work:?}"' EXIT
fi
cat >"$work/manifest"
: >"$work/stat"
: >"$work/sums"
: >"$work/known"
# what is to be removed; empty without DELETE
: >"$work/extra"
: >"$work/extra_dirs"
sr_have find || sr_missing find
sr_have xargs || sr_missing xargs

# each COMMAND...: runs it with the lines of standard input as arguments.
each() { tr '\n' '\0' | xargs -0 "$@"; }
# names prints what find finds, one on a line; a newline in a name is \001.
names() {
	if find / -prune -print0 >/dev/null 2>&1; then
		find . -xdev "$@" -print0
	else
		find . -xdev "$@" -exec printf '%s\0' {} +
	fi >"$work/found" || sr_fail "cannot read all of $dest"
	tr '\0\n' '\n\001' <"$work/found"
}
# left prints those of standard input that the manifest does not have.
left() {
	awk 'FNR == NR { sub(/^[^ ]* [^ ]* [^ ]* /, ""); there[$0] = 1; next } !($0 in there)' "$work/manifest" -
}

if [ -d "$dest" ]; then
	cd -- "$dest" || sr_fail "cannot enter $dest"
	if [ "$delete" = 1 ]; then
		real=$(pwd -P)
		while [ "$real" != "${real#//}" ]; do real=${real#/}; done
		case $real in
		/*/*) ;;
		*) sr_fail "$dest: delete works neither in the root directory nor in one directly below it" precondition ;;
		esac
	fi
	if stat -c %a / >/dev/null 2>&1; then
		opt=-c format='%f %a %u %g %n'
	elif stat -f %Lp / >/dev/null 2>&1; then
		opt=-f format='%p %Mp%Lp %u %g %N'
	else
		sr_missing stat
	fi
	# those that are not there are errors
	sed 's/^[^ ]* [^ ]* [^ ]* //' "$work/manifest" | each stat "$opt" "$format" -- >"$work/stat" 2>/dev/null || :
	if [ -n "$root" ]; then
		cp "$work/stat" "$work/trust"
		# a name with a newline can only make this refuse more
		[ "$delete" = 0 ] || find . -xdev -type d -exec stat "$opt" "$format" -- {} + >>"$work/trust" 2>/dev/null || sr_fail "cannot read all of $dest"
		awk '
			$1 !~ /^4/ { next }
			{ m = $2; sub(/^0+/, "", m); o = substr(m, length(m)); g = substr(m, length(m) - 1, 1) }
			$3 != 0 || o ~ /[2367]/ { print "-", $0; next }
			g ~ /[2367]/ { print $4, $0 }' "$work/trust" | while read -r g _ _ _ _ path; do
			if [ "$g" = - ] || people "$g"; then
				printf '%s\n' "$path"
				break
			fi
		done >"$work/shared"
		if [ -s "$work/shared" ]; then sr__untrusted "$dest/$(sed 's,^\./,,' "$work/shared")"; fi
	fi
	awk -v known="$work/known" '
		FILENAME ~ /stat$/ { k = $1; sub(/^[^ ]* [^ ]* [^ ]* [^ ]* /, ""); if (k ~ /^(8...|10....)$/) file[$0] = 1; next }
		$1 == "f" { sub(/^[^ ]* [^ ]* [^ ]* /, ""); if ($0 in file) print >known }' "$work/stat" "$work/manifest"
	if [ -s "$work/known" ]; then
		if sr_have sha256sum; then
			each sha256sum -- <"$work/known" >"$work/sums" 2>/dev/null || : # a file that cannot be read is another one
		else
			while IFS= read -r f; do printf '%s  %s\n' "$(sr_sha256 "$f")" "$f"; done <"$work/known" >"$work/sums"
		fi
	fi
	if [ "$delete" = 1 ]; then
		names -path "./$stage" -prune -o ! -type d >"$work/all"
		left <"$work/all" >"$work/extra"
		names -path "./$stage" -prune -o -type d >"$work/all"
		left <"$work/all" >"$work/extra_dirs"
	fi
fi

awk -v mode="$mode" -v dir_mode="$dir_mode" -v uid="$uid" -v gid="$gid" '
	FILENAME ~ /stat$/ {
		k = $1
		has = $2
		sub(/^0+/, "", has)
		if (has == "") has = 0
		who = $3 " " $4
		sub(/^[^ ]* [^ ]* [^ ]* [^ ]* /, "")
		kind[$0] = k ~ /^(8...|10....)$/ ? "f" : k ~ /^4....?$|^4...$/ ? "d" : k ~ /^(a...|12....)$/ ? "l" : "o"
		is[$0] = has " " who
		next
	}
	FILENAME ~ /sums$/ { sum[substr($0, 67)] = $1; next }
	{
		want = $1
		hash = $3
		sub(/^[^ ]* [^ ]* [^ ]* /, "")
		if (!($0 in kind)) { print "n", FNR; next }
		if (kind[$0] != want) { print "!", kind[$0], $0; next }
		if (want == "f" && sum[$0] != hash) { print "c", FNR, is[$0]; next }
		split(is[$0], at, " ")
		m = want == "f" ? mode : dir_mode
		if (m != "" && m != at[1] || uid != "" && uid != at[2] || gid != "" && gid != at[3]) print "a", FNR
	}' "$work/stat" "$work/sums" "$work/manifest" >"$work/plan"
wrong=$(sed -n 's/^! //p' "$work/plan" | sed -n 1p)
if [ -n "$wrong" ]; then
	case $wrong in
	f*) is="a file" ;; d*) is="a directory" ;; l*) is="a symbolic link" ;; *) is="a special file" ;;
	esac
	sr_fail "$dest/${wrong#? ./} is $is, and something else in the project: remove it first with file.absent" precondition
fi
if [ "$action" = look ]; then
	cat "$work/plan"
	cat "$work/extra" "$work/extra_dirs" | awk '++n <= 20 { print "x", substr($0, 3) } END { print "X", n + 0 }'
	exit 0
fi

# of LETTERS KIND prints the paths of the lines of the plan, which has them in
# the order of the manifest.
of() {
	awk -v letters="$1" -v want="$2" '
		FNR == NR { if (index(letters, $1)) take[$2] = 1; next }
		(FNR in take) && $1 == want { sub(/^[^ ]* [^ ]* [^ ]* /, ""); print }' "$work/plan" "$work/manifest"
}
cannot="cannot change all of $dest, some of which is as it was"

of nc f >"$work/send"
if [ -s "$work/send" ]; then
	mkdir "$stage/tree" || sr_fail "cannot write in $dest"
	if [ -e "$stage/archive" ]; then
		sr_have tar || sr_missing tar
		tar -xpf "$stage/archive" -C "$stage/tree" >&2 || sr_fail "cannot unpack the files"
		rm -f -- "$stage/archive"
	fi
	while IFS= read -r f; do
		[ -f "$stage/tree/$f" ] || sr_fail "$dest/${f#./} was changed by someone else in the meantime" concurrent_modification
	done <"$work/send"
	# as another user than root, tar gives them the group of that user
	[ -z "$own" ] || find "$stage/tree" -type f -exec chown -h -- "$own" {} + || sr_fail "cannot give the files to $own"
	[ -z "$mode" ] || find "$stage/tree" -type f -exec chmod -- "0000$mode" {} + || sr_fail "cannot change the mode of the files"
fi
of n d | grep -vx '\.' >"$work/new" || :
if [ -s "$work/new" ]; then
	each mkdir -m 755 -- <"$work/new" || sr_fail "$cannot"
	[ -z "$own" ] || each chown -h -- "$own" <"$work/new" || sr_fail "$cannot"
fi
if [ -s "$work/send" ]; then
	if sr_have selinuxenabled && selinuxenabled; then
		while IFS= read -r f; do
			[ ! -e "$f" ] || sr_label "$stage/tree/$f" "$f"
		done <"$work/send"
	fi
	sed 's,/[^/]*$,,' "$work/send" | sort -u >"$work/all"
	while IFS= read -r d; do
		# shellcheck disable=SC2016 # for the other sh
		find "$stage/tree/$d" -mindepth 1 -maxdepth 1 -type f -exec sh -c 'mv -f -- "$@" "$0/"' "$d" {} + </dev/null || sr_fail "$cannot"
	done <"$work/all"
fi
of a f >"$work/all"
if [ -s "$work/all" ]; then
	[ -z "$own" ] || each chown -h -- "$own" <"$work/all" || sr_fail "$cannot"
	[ -z "$mode" ] || each chmod -- "0000$mode" <"$work/all" || sr_fail "$cannot"
fi
if [ -s "$work/extra" ]; then
	tr '\n\001' '\0\n' <"$work/extra" | xargs -0 rm -f -- || sr_fail "$cannot"
fi
if [ -s "$work/extra_dirs" ]; then
	sort -r "$work/extra_dirs" | tr '\n\001' '\0\n' | xargs -0 rmdir -- || sr_fail "$cannot"
fi
# from the bottom, as a mode may take the right to write away
of na d | sort -r >"$work/all"
if [ -s "$work/all" ]; then
	[ -z "$own" ] || each chown -h -- "$own" <"$work/all" || sr_fail "$cannot"
	[ -z "$dir_mode" ] || each chmod -- "0000$dir_mode" <"$work/all" || sr_fail "$cannot"
fi

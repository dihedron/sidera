# user.user: NAME STATE UID GROUP GROUPS APPEND SHELL HOME COMMENT SYSTEM
# CREATE_HOME REMOVE_HOME SET_COMMENT. SET_COMMENT says that COMMENT is given,
# as an empty one is a comment too. GROUPS is "-" when not given, else names
# with spaces between. The hash of the password, or nothing, is on standard input.
name=$1 state=$2 uid=$3 group=$4 groups=$5 append=$6 shell=$7 home=$8 comment=$9
shift 9
system=$1 create_home=$2 remove_home=$3 set_comment=$4
IFS= read -r hash || :
entry=
os=$(sr_os)
shadow=/etc/shadow
case $os in FreeBSD | OpenBSD | NetBSD) shadow=/etc/master.passwd ;; esac
# needs: as need, where the tools may be missing. The BSDs have theirs.
needs() { [ "$shadow" != /etc/shadow ] || need "$@"; }
field() { printf '%s\n' "$entry" | cut -d : -f "$1"; }

# add_bsd: pw is useradd with other names; none of the three has -M, and -r is
# missing or wants a range.
add_bsd() {
	[ -n "$uid" ] || [ "$system" = 0 ] || uid=$(spare_id)
	set --
	[ -z "$uid" ] || set -- "$@" -u "$uid"
	if [ -n "$group" ]; then
		set -- "$@" -g "$group"
	elif [ -n "$(in_file /etc/group "$name")" ]; then
		set -- "$@" -g "$name"
	elif [ "$os" = NetBSD ]; then
		set -- "$@" -g =uid # or it would be the group users
	fi
	[ -z "$shell" ] || set -- "$@" -s "$shell"
	[ -z "$home" ] || set -- "$@" -d "$home"
	[ -z "$comment" ] || set -- "$@" -c "$comment"
	[ "$create_home" = 0 ] || set -- "$@" -m
	if [ "$os" = FreeBSD ]; then pw useradd -n "$name" "$@"; else useradd "$@" -- "$name"; fi
}
add() {
	if [ "$shadow" != /etc/shadow ]; then
		add_bsd
	elif sr_have useradd; then
		set --
		[ -z "$uid" ] || set -- "$@" -u "$uid"
		if [ -n "$group" ]; then
			set -- "$@" -g "$group"
		elif [ -n "$(in_file /etc/group "$name")" ]; then
			set -- "$@" -g "$name"
		fi
		[ -z "$shell" ] || set -- "$@" -s "$shell"
		[ -z "$home" ] || set -- "$@" -d "$home"
		[ -z "$comment" ] || set -- "$@" -c "$comment"
		[ "$system" = 0 ] || set -- "$@" -r
		if [ "$create_home" = 1 ]; then set -- "$@" -m; else set -- "$@" -M; fi
		useradd "$@" -- "$name"
	elif sr_have adduser; then
		set -- -D
		[ -z "$uid" ] || set -- "$@" -u "$uid"
		if [ -n "$group" ]; then
			set -- "$@" -G "$group"
		elif [ -n "$(in_file /etc/group "$name")" ]; then
			set -- "$@" -G "$name"
		fi
		[ -z "$shell" ] || set -- "$@" -s "$shell"
		[ -z "$home" ] || set -- "$@" -h "$home"
		[ -z "$comment" ] || set -- "$@" -g "$comment"
		[ "$system" = 0 ] || set -- "$@" -S
		[ "$create_home" = 1 ] || set -- "$@" -H
		adduser "$@" "$name"
	else
		echo "neither useradd nor adduser is installed" >&2
		return 1
	fi
}
# admit: a new account is locked with "!" as its password. An sshd without PAM,
# as Alpine's, then refuses its keys as well. "*" is no password either, and
# lets the keys in.
admit() {
	add || return
	[ -z "$hash" ] || return 0 # it follows
	if [ -e /etc/alpine-release ] && sr_have chpasswd; then printf '%s:*\n' "$name" | chpasswd -e; fi
}
# own_home sets path to the home, if it is one that goes with the user.
own_home() {
	path=$(field 6)
	while [ "${path%/}" != "$path" ]; do path=${path%/}; done
	why=
	if [ ! -e "$path" ] && [ ! -L "$path" ]; then
		path=
		return
	fi
	case $path in
	*/./* | */../* | *//* | */. | */..) why="is not a plain path" ;;
	/*/*) ;;
	*) why="is a directory of the system" ;;
	esac
	if [ -n "$why" ]; then
		:
	elif [ -L "$path" ] || [ ! -d "$path" ]; then
		why="is not a directory"
	else
		owner=$(sr_stat "$path" | cut -d ' ' -f 2)
		if [ "$owner" != "$(field 3)" ]; then
			why="does not belong to the user"
		elif cut -d ' ' -f 2 /proc/mounts 2>/dev/null | grep -qxF -- "$path"; then
			why="is a file system of its own"
		fi
	fi
	if [ -n "$why" ]; then
		sr_warn "the home $(field 6) stays: it $why"
		path=
	fi
}
remove() {
	set --
	if [ "$os" = FreeBSD ]; then
		[ "$remove_home" = 0 ] || set -- -r
		pw userdel -n "$name" "$@"
	elif sr_have userdel; then
		[ "$remove_home" = 0 ] || set -- -r
		userdel "$@" -- "$name"
	else
		# --remove-home of BusyBox follows a directory that the user swaps for
		# a link meanwhile
		path=
		if [ "$remove_home" = 1 ]; then
			own_home
			[ -z "$path" ] || sr_trusted_parent "$path" "" new
		fi
		deluser "$name" || return
		if [ -n "$path" ]; then
			keep_out
			rm -rf -- "$path"
		fi
	fi
}
set_field() { if [ "$os" = FreeBSD ]; then pw usermod -n "$name" "$1" "$2"; else usermod "$1" "$2" -- "$name"; fi; }
# modify OPTION VALUE WHAT OLD
modify() {
	if [ "$2" != "$4" ]; then
		need_root "changing a user"
		needs "changing the $3 of user $name" "Alpine has it in the package shadow" usermod
		change "$3 of $name: $4 -> $2" set_field "$1" "$2"
	fi
}
# member_of prints the groups that list the user, with spaces between.
member_of() { awk -F: -v n="$name" '{ k = split($4, m, ","); for (i = 1; i <= k; i++) if (m[i] == n) printf "%s ", $1 }' /etc/group; }
join() {
	case $os in
	FreeBSD) pw groupmod -n "$1" -m "$name" ;;
	OpenBSD | NetBSD) usermod -G "$1" -- "$name" ;; # adds
	*) if sr_have usermod; then usermod -a -G "$1" -- "$name"; else addgroup "$name" "$1"; fi ;;
	esac
}
leave() {
	case $os in
	FreeBSD) pw groupmod -n "$1" -d "$name" ;;
	OpenBSD)
		rest=
		for other in $(member_of); do
			[ "$other" = "$1" ] || rest=$rest${rest:+,}$other
		done
		usermod -S "$rest" -- "$name"
		;;
	*) if sr_have gpasswd; then gpasswd -d "$name" "$1"; else delgroup "$name" "$1"; fi ;;
	esac
}
# known_hash: a hash of a kind that crypt(3) of the system does not know would
# lock the account.
known_hash() {
	# shellcheck disable=SC2016 # the dollars are of the hashes
	case $os:$hash in
	OpenBSD:'$2'[aby]'$'* | NetBSD:'$2'[aby]'$'* | NetBSD:'$argon2'* | NetBSD:'$sha1$'* | *:[*!]*) return 0 ;;
	OpenBSD:* | NetBSD:*) return 1 ;;
	esac
}
set_password() {
	case $os in
	FreeBSD) printf '%s\n' "$hash" | pw usermod -n "$name" -H 0 ;;
	OpenBSD | NetBSD) # usermod -p would show it to everybody in ps
		dir=$(sr_mktemp -d) || return 1
		trap 'rm -rf -- "$dir"' EXIT
		(
			umask 077
			printf '%s:%s\n' "$name" "$hash" >"$dir/new"
			cat >"$dir/edit" <<-'EOF'
				#!/bin/sh
				dir=${0%/*}
				awk -F: -v OFS=: 'NR == FNR { name = $1; hash = $2; next } $1 == name { $2 = hash } { print }' "$dir/new" "$1" >"$dir/file" &&
					cat "$dir/file" >"$1"
			EOF
			chmod 700 "$dir/edit"
		) && EDITOR="$dir/edit" VISUAL="$dir/edit" vipw &&
			[ "$(in_file "$shadow" "$name" | cut -d : -f 2)" = "$hash" ]
		;;
	*) printf '%s:%s\n' "$name" "$hash" | chpasswd -e ;;
	esac
}

plan() {
	entry=$(in_file /etc/passwd "$name")
	if [ "$state" = absent ]; then
		if [ -n "$entry" ]; then
			need_root "removing a user"
			needs "removing a user" "" userdel deluser
			change "remove user $name" remove
		fi
		return 0
	fi
	[ -z "$group" ] || need_group "$group"
	if [ -z "$entry" ]; then
		need_root "adding a user"
		needs "adding a user" "" useradd adduser
		change "add user $name" admit
		entry=$(in_file /etc/passwd "$name")
	else
		[ -z "$uid" ] || modify -u "$uid" uid "$(field 3)"
		if [ -n "$group" ]; then
			want=$(gid_of "$group")
			modify -g "${want:-$group}" group "$(field 4)"
		fi
		[ "$set_comment" = 0 ] || modify -c "$comment" comment "$(field 5)"
		[ -z "$home" ] || modify -d "$home" home "$(field 6)"
		[ -z "$shell" ] || modify -s "$shell" shell "$(field 7)"
	fi
	if [ "$groups" != - ]; then
		now=" $(member_of)"
		for g in $groups; do
			case $now in
			*" $g "*) ;;
			*)
				need_root "changing the groups of a user"
				need_group "$g"
				needs "adding a user to a group" "" usermod addgroup
				change "add $name to group $g" join "$g"
				;;
			esac
		done
		if [ "$append" = 0 ]; then
			for g in $now; do
				case " $groups " in
				*" $g "*) ;;
				*)
					need_root "changing the groups of a user"
					# NetBSD lists users in their login group as well
					[ "$os" != NetBSD ] || [ "$(gid_of "$g")" != "$(field 4)" ] || continue
					[ "$os" != NetBSD ] || sr_fail "NetBSD has no tool that removes a user from a group: take $name out of $g with vigr, or pass append = True" precondition
					needs "removing a user from a group" "" gpasswd delgroup
					change "remove $name from group $g" leave "$g"
					;;
				esac
			done
		fi
	fi
	if [ -n "$hash" ]; then
		need_root "a password, kept in $shadow,"
		known_hash || sr_fail "$os does not know the kind of this password hash, and the account would be locked: OpenBSD takes bcrypt, NetBSD bcrypt or argon2" precondition
		if [ "$(in_file "$shadow" "$name" | cut -d : -f 2)" != "$hash" ]; then
			needs "setting a password" "" chpasswd
			change "password of $name" set_password
		fi
	fi
}
converge plan
if [ "$state" = present ] && [ -n "$entry" ]; then
	entry=$(in_file /etc/passwd "$name")
	sr_emit out uid "$(field 3)"
	sr_emit out gid "$(field 4)"
	sr_emit out home "$(field 6)"
fi

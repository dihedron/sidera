# authorized_keys: ACTION USER [OLD NEW]. ~/.ssh/authorized_keys of a user.
# "look" prints a line, whose words say what differs, and then the file as it
# is. "set" replaces it with standard input, whose checksum is NEW, if what is
# there has the checksum OLD; no file counts as an empty one.
#
# The home belongs to the user, who could put a link in the place of any file
# in it. So everything in it is done with the rights of the user, also when
# this is root.
action=$1 user=$2

# entry prints the line of the user in passwd.
entry() {
	if sr_have getent; then getent passwd "$user"; else k=$user awk -F: '$1 == ENVIRON["k"] { print; exit }' /etc/passwd; fi
}
line=$(entry) || line=
if [ -z "$line" ]; then
	[ "$action" = look ] || sr_fail "there is no user $user: user.user makes it" precondition
	sr_emit out home ''
	exit 0
fi
gid=$(printf '%s\n' "$line" | cut -d : -f 4)
home=$(printf '%s\n' "$line" | cut -d : -f 6)
case $home in
/?*) ;;
*) sr_fail "the user $user has no home directory" precondition ;;
esac
export SR_SSH="$home/.ssh"
sr_emit out home "$home"

# as_user SCRIPT runs a script with the rights of the user, whatever the login
# shell is. setpriv comes first, as it asks no PAM, which refuses an account that
# has expired, and writes no log; the one of BusyBox cannot do it. The su of the
# BSDs have no option for the shell, or another one.
as_user() {
	if [ "$(id -un)" = "$user" ]; then
		sh -c "$1" 3>&-
	elif [ "$(id -u)" != 0 ]; then
		sr_fail "the keys of $user cannot be changed as $(id -un): it may need _become = True" permission
	elif sr_have setpriv && setpriv --reuid "$user" --regid "$gid" --init-groups true 2>/dev/null; then
		setpriv --reuid "$user" --regid "$gid" --init-groups sh -c "$1" 3>&-
	else
		sr_have su || sr_missing setpriv su
		case $(sr_os) in
		FreeBSD | NetBSD) SHELL=/bin/sh su -m "$user" -c "$1" 3>&- ;;
		*) su -s /bin/sh "$user" -c "$1" 3>&- ;;
		esac
	fi
}

# failed STATUS: what the scripts below say with their status.
failed() {
	case $1 in
	20) sr_fail "$home is not there: file.directory makes it" precondition ;;
	21) sr_fail "$SR_SSH is a symbolic link, or no directory" precondition ;;
	22) sr_fail "$SR_SSH/authorized_keys is a symbolic link, or no regular file" precondition ;;
	23) sr_fail "$user may not read or write $SR_SSH" permission ;;
	esac
	sr_fail "cannot work as $user: status $1"
}

# shellcheck disable=SC2016 # for the sh of the user
known='cd / && [ -d "${SR_SSH%/.ssh}" ] || exit 20
[ ! -L "$SR_SSH" ] || exit 21
[ ! -e "$SR_SSH" ] || [ -d "$SR_SSH" ] || exit 21
[ ! -e "$SR_SSH" ] || [ -x "$SR_SSH" ] || exit 23
f=$SR_SSH/authorized_keys
[ ! -L "$f" ] || exit 22
[ ! -e "$f" ] || [ -f "$f" ] || exit 22
'
# shellcheck disable=SC2016
read_it="$known"'
[ -e "$f" ] || exit 0
cat "$f" || exit 23
'
# shellcheck disable=SC2016
look="$known"'
[ ! -d "$SR_SSH" ] || [ -n "$(find "$SR_SSH" -prune -perm 700)" ] || printf "directory "
if [ -e "$f" ]; then
	[ -n "$(find "$f" -prune -perm 600)" ] || printf "file "
	echo there
	cat "$f" || exit 23
else
	echo absent
fi
'
# shellcheck disable=SC2016
write="$known"'
umask 077
[ -d "$SR_SSH" ] || mkdir "$SR_SSH" || exit 23
chmod 700 "$SR_SSH" || exit 23
! command -v restorecon >/dev/null 2>&1 || restorecon "$SR_SSH" >/dev/null 2>&1
new=$SR_SSH/.sr.$$
trap '\''rm -f "$new"'\'' EXIT
trap "exit 129" HUP
trap "exit 130" INT
trap "exit 143" TERM
rm -f "$new"
set -C
cat >"$new" && chmod 600 "$new" && mv -f "$new" "$f" || exit 23
'

if [ "$action" = look ]; then
	as_user "$look" || failed "$?"
	exit 0
fi
old=$3 sum=$4
work=$(sr_mktemp -d) || sr_fail "cannot make a temporary directory"
trap 'rm -rf -- "${work:?}"' EXIT
cat >"$work/new"
[ "$(sr_sha256 "$work/new")" = "$sum" ] || sr_fail "the content arrived damaged"
as_user "$read_it" >"$work/old" </dev/null || failed "$?"
have=$(sr_sha256 "$work/old")
[ "$have" = "$old" ] || sr_fail "$SR_SSH/authorized_keys was changed by someone else in the meantime" concurrent_modification
as_user "$write" <"$work/new" || failed "$?"

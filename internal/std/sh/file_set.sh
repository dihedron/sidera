# file_set: ACTION PATH [ARGUMENTS]. The changes of the file operations that
# carry no content.
action=$1 path=$2
shift 2

# own MODE OWNER: the mode comes last, because chown clears setuid bits. With
# fewer than five digits, GNU chmod leaves the setgid bit of a directory.
own() {
	sr_trusted_parent "$path" "$2"
	if [ -L "$path" ]; then
		sr_fail "$path is a symbolic link" precondition
	fi
	if [ -n "$2" ]; then
		chown -h -- "$2" "$path" || sr_fail "cannot give $path to $2"
	fi
	if [ -n "$1" ]; then
		if [ -L "$path" ]; then
			sr_fail "$path is a symbolic link" precondition
		fi
		chmod -- "0000$1" "$path" || sr_fail "cannot change the mode of $path"
	fi
}

case $action in
directory) # MODE OWNER PARENTS
	sr_trusted_parent "$path" "$2" new
	if [ -L "$path" ]; then
		sr_fail "$path is a symbolic link" precondition
	fi
	if [ ! -d "$path" ]; then
		if [ "$3" = 1 ]; then
			mkdir -p -- "$path" || sr_fail "cannot make $path"
		else
			mkdir -- "$path" || sr_fail "cannot make $path"
		fi
		sr_label "$path" "$path"
		set -- "${1:-755}" "$2"
	fi
	own "$1" "$2"
	;;
attrs) # MODE OWNER
	own "$1" "$2"
	;;
link) # TARGET
	sr_trusted_parent "$path" "" new
	rm -f -- "$path"
	# In /tmp somebody may put a link to a directory here now: -n does not
	# write in that directory.
	ln -sn -- "$1" "$path" || sr_fail "cannot make the link $path"
	[ -L "$path" ] || sr_fail "$path was replaced while it was made" concurrent_modification
	;;
absent) # RECURSE
	sr_trusted_parent "$path" "" new
	if [ "$1" = 1 ]; then
		keep_out
		rm -rf -- "$path" || sr_fail "cannot remove $path"
	elif [ -d "$path" ] && [ ! -L "$path" ]; then
		rmdir -- "$path" || sr_fail "cannot remove $path; recurse = True removes a directory with its content"
	else
		rm -f -- "$path" || sr_fail "cannot remove $path"
	fi
	;;
esac

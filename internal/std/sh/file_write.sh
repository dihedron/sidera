# file_write: PATH MODE OWNER SHA256 OLD. Replaces a file with standard input,
# if what is there still has the checksum OLD ("absent": nothing is there;
# empty: whatever it is). QUIET ARG... after these: a program judges the new
# file first, whose path stands for {} in ARG; with QUIET 1, what it prints is
# not repeated.
sr_trusted_parent "$1" "$3" new
if [ -L "$1" ] || { [ -e "$1" ] && [ ! -f "$1" ]; }; then
	sr_fail "$1 is not a regular file" precondition
fi
new=$(sr_mktemp "$(sr_dirname "$1")") || sr_fail "cannot write in the directory of $1"
trap 'rm -f -- "$new"' EXIT
cat >"$new"
if [ "$(sr_sha256 "$new")" != "$4" ]; then
	sr_fail "the content arrived damaged"
fi
if [ -n "$3" ]; then
	chown -- "$3" "$new" || sr_fail "cannot give $1 to $3"
fi
chmod -- "$2" "$new"
path=$1 sum=$4 old=$5
shift 5
if [ "$#" -gt 1 ]; then
	quiet=$1
	shift
	for arg do
		shift
		case $arg in *"{}"*) arg=${arg%%"{}"*}$new${arg#*"{}"} ;; esac
		set -- "$@" "$arg"
	done
	sr_have "$1" || sr_missing "$1"
	status=0
	said=$("$@" </dev/null 2>&1 3>&-) || status=$?
	if [ "$status" != 0 ]; then
		[ "$quiet" = 0 ] || said="what it says is left out, as the content is secret"
		sr_fail "$path stays as it was: $1 refuses the new content, with status $status: $(printf %s "$said" | tail -c 4096)" invalid_content
	fi
	[ "$(sr_sha256 "$new")" = "$sum" ] || sr_fail "$path stays as it was: $1 changed the new file" invalid_content
fi
# as late as possible
have=absent
if [ -e "$path" ]; then
	have=$(sr_sha256 "$path")
fi
if [ -n "$old" ] && [ "$have" != "$old" ]; then
	sr_fail "$path was changed by someone else in the meantime" concurrent_modification
fi
sr_replace "$new" "$path"

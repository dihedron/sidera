#!/bin/sh
# lists the users, 'all' of them
set -eu
name=${1:-"a b"} LC_ALL=C sort -u /etc/passwd | while IFS= read -r line; do
	echo "user $name has $(wc -l "$line" | cut -d ' ' -f 1) lines # no comment" >&2
done
for f in a b; do
	case $f in
	a | "x y") echo it\'s a#b ;;
	*) if [ -e "$f" ]; then rm -- "$f"; fi ;;
	esac
done
cat <<-'END' >out; n=$((n + 1))
	if this is $text
	END
f() { ! `date`; }
f

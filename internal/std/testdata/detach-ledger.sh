# FILE [SECONDS]: a line at the start and one at the end, with a child that
# would go on by itself.
echo begun >>"$1"
sleep "${2:-1}" &
echo "$!" >"$1.child"
wait
echo ended >>"$1"
echo said

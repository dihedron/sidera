# disk_list reports the block devices, as lsblk has them, their names by-id, and why
# each that nothing else uses is not empty.
disk_ready
sr_have lsblk || sr_missing lsblk
sr_emit out lsblk "$(lsblk -J -b -o NAME,PATH,PKNAME,TYPE,SIZE,RO,MODEL,SERIAL,FSTYPE,UUID,LABEL,MOUNTPOINT)"
links=$(sr_mktemp)
for link in /dev/disk/by-id/*; do
	[ ! -L "$link" ] || printf '%s %s\n' "$(readlink -f -- "$link")" "$link"
done >"$links"
sr_emit out links "$(cat "$links")"
rm -f -- "$links"
lsblk -nrpo NAME,TYPE | sort -u | while read -r name kind; do
	case $kind in rom | loop) continue ;; esac
	disk_find "$name" || continue
	sr_emit out "reason:$name" "$(disk_reason)"
done

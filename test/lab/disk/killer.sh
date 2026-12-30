#!/bin/bash
# In the machine: for SECONDS_TO_RUN ($1), kills what the operations of disk run, and
# their shells, at random moments; and prints how much it killed.
end=$((SECONDS + $1))
killed=0
while [ "$SECONDS" -lt "$end" ]; do
	sleep "0.$((RANDOM % 25 + 5))"
	for tool in mkfs.ext4 mkfs.xfs lvm sfdisk dd flock partx udevadm; do
		if pkill -9 -x "$tool"; then killed=$((killed + 1)); fi
	done
	if [ $((RANDOM % 2)) = 1 ] && pkill -9 -x 'sh|dash'; then killed=$((killed + 1)); fi
done
echo "$killed"

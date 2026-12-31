#!/bin/sh
set -eu
# makes sshd, which is process 1, trust the authority of $1
printf "%s\n" "$1" >/etc/ssh/lab_ca.pub
{
	echo "TrustedUserCAKeys /etc/ssh/lab_ca.pub"
	cat /etc/ssh/sshd_config
} >/tmp/sshd_config
cat /tmp/sshd_config >/etc/ssh/sshd_config
kill -HUP 1

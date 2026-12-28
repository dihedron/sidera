#!/bin/sh
# The users and the units of "sidera serve". Nothing starts by itself: the
# units need a configuration first.
set -eu
[ -d /run/systemd/system ] || exit 0
systemd-sysusers sidera.conf || true
systemd-tmpfiles --create sidera.conf || true
systemctl daemon-reload || true

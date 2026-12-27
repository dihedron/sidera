# facts.gather: SUBSETS... Raw answers; the plugin reads them.
for subset; do
	case $subset in
	os)
		sr_emit out uname "$(uname -s)
$(uname -r)
$(uname -m)
$(uname -n)"
		if [ -r /etc/os-release ]; then
			sr_emit out os_release "$(cat /etc/os-release)"
		fi
		;;
	hardware)
		sr_emit out cpus "$(getconf _NPROCESSORS_ONLN 2>/dev/null || getconf NPROCESSORS_ONLN 2>/dev/null || sysctl -n hw.ncpu 2>/dev/null || echo 0)"
		if [ -r /proc/meminfo ]; then
			sr_emit out memory_kb "$(awk '$1 == "MemTotal:" { print $2; exit }' /proc/meminfo)"
		else
			m=$(sysctl -n hw.physmem64 2>/dev/null) || m= # NetBSD
			[ -n "$m" ] || m=$(sysctl -n hw.physmem 2>/dev/null) || m=0
			sr_emit out memory_kb "$((m / 1024))"
		fi
		;;
	net)
		sr_emit out fqdn "$(hostname -f 2>/dev/null || uname -n)"
		if sr_have ip; then
			sr_emit out addresses "$(ip -o addr show)"
		elif sr_have ifconfig; then
			sr_emit out addresses "$(ifconfig -a | awk '
				/^[^ \t]/ { i = $1; sub(/:$/, "", i) }
				$1 == "inet" || $1 == "inet6" { a = $2; sub(/^addr:/, "", a); sub(/%.*/, "", a); print "0: " i " " $1 " " a }')"
		else
			sr_warn "facts: neither ip nor ifconfig is installed: no addresses"
		fi
		;;
	mounts)
		sr_emit out df "$(df -kP 2>/dev/null || :)"
		if [ -r /proc/mounts ]; then
			sr_emit out mounts "$(cat /proc/mounts)"
		else
			sr_emit out mount "$(mount 2>/dev/null || :)"
		fi
		;;
	packages)
		# shellcheck disable=SC2016 # the braces are for dpkg-query
		if [ "$(sr_os)" = FreeBSD ]; then
			sr_emit out packages "$(ASSUME_ALWAYS_YES=no pkg query '%n %v' </dev/null)"
		elif [ "$(sr_os)" = OpenBSD ]; then
			sr_emit out packages "$(pkg_info -q -A | sed 's/-\([0-9][^-]*\(-[a-z][a-z0-9_-]*\)\{0,1\}\)$/ \1/')"
		elif [ "$(sr_os)" = NetBSD ]; then
			sr_emit out packages "$(pkg_info -a | sed 's/ .*//; s/-\([^-]*\)$/ \1/')"
		elif sr_have dpkg-query; then
			sr_emit out packages "$(dpkg-query -W -f '${Status}\t${Package} ${Version}\n' | sed -n 's/^[a-z-]* ok installed\t//p')"
		elif sr_have rpm; then
			sr_emit out packages "$(rpm -qa --qf '%{NAME} %{VERSION}-%{RELEASE}\n')"
		elif sr_have apk; then
			sr_emit out packages "$(apk info -v 2>/dev/null | sed 's/-\([^-]*-r[0-9]*\)$/ \1/')"
		elif sr_have pacman; then
			sr_emit out packages "$(pacman -Q)"
		else
			sr_warn "facts: no package database that can be read"
		fi
		;;
	services)
		if [ -d /run/systemd/system ]; then
			# a unit that is not in use is not among the loaded ones
			sr_emit out services "$({
				systemctl list-unit-files --type=service --no-legend --no-pager | awk '$1 !~ /@\.service$/ { print $1, "stopped" }'
				systemctl list-units --type=service --state=active --plain --no-legend --no-pager | awk '{ print $1, "started" }'
			} | sed 's/\.service / /')"
		elif sr_have rc-service; then
			sr_emit out services "$(for s in $(rc-service -l); do
				if rc-service "$s" status >/dev/null 2>&1 3>&-; then echo "$s started"; else echo "$s stopped"; fi
			done)"
		elif [ "$(sr_os)" = OpenBSD ]; then
			sr_emit out services "$({
				rcctl ls all | sed 's/$/ stopped/'
				rcctl ls started | sed 's/$/ started/'
			})"
		elif [ -f /etc/rc.subr ]; then
			# the others in there are no services, and may not know "status"
			sr_emit out services "$(grep -l '^[[:space:]]*run_rc_command' /etc/rc.d/* /usr/local/etc/rc.d/* 2>/dev/null | while read -r s; do
				if "$s" onestatus </dev/null >/dev/null 2>&1 3>&-; then echo "${s##*/} started"; else echo "${s##*/} stopped"; fi
			done)"
		else
			sr_warn "facts: services are listed for systemd, OpenRC and the BSDs only"
		fi
		;;
	esac
done

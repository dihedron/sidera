# service.service: NAME STATE ENABLED DAEMON_RELOAD MASKED. STATE, ENABLED and
# MASKED may be empty: then they stay as they are.
name=$1 state=$2 enabled=$3 reload=$4 mask=$5

# runlevels prints those of OpenRC that start the service: "NAME | LEVEL...".
runlevels() { rc-update show 2>/dev/null | n="$name" awk '$1 == ENVIRON["n"] { for (i = 3; i <= NF; i++) print $i }'; }
# rcvar prints NetBSD's switch of the service: NAME=VALUE; nothing if it has none.
rcvar() { "/etc/rc.d/$name" rcvar 2>/dev/null | sed -n 's/^\$\{0,1\}\([A-Za-z0-9_]*=.*\)$/\1/p' | sed -n 1p; }
# switch YES|NO sets it in the service's own file, which is read after rc.conf.
switch() {
	var=$(rcvar)
	var=${var%%=*}
	[ -n "$var" ] || return 1
	mkdir -p /etc/rc.conf.d
	{
		[ ! -f "/etc/rc.conf.d/$name" ] || v="$var" awk 'index($0, ENVIRON["v"] "=") != 1' "/etc/rc.conf.d/$name"
		printf '%s=%s\n' "$var" "$1"
	} | sr_write_atomic "/etc/rc.conf.d/$name" 644
}
enabled() {
	case $backend in
	freebsd) service "$name" enabled >/dev/null 2>&1 ;;
	openbsd) rcctl get "$name" status >/dev/null 2>&1 ;;
	netbsd)
		case $(rcvar) in
		'' | *=[Yy][Ee][Ss] | *=[Tt][Rr][Uu][Ee] | *=[Oo][Nn] | *=1) return 0 ;;
		esac
		return 1
		;;
	systemd)
		case $(systemctl is-enabled -- "$name" 2>/dev/null || :) in
		enabled | enabled-runtime | alias | static | indirect | generated) return 0 ;;
		esac
		return 1
		;;
	openrc) [ -n "$(runlevels)" ] ;;
	sysv)
		for link in /etc/rc[2345].d/S[0-9][0-9]"$name"; do
			[ ! -e "$link" ] || return 0
		done
		return 1
		;;
	runit) [ -e "/etc/service/$name" ] || [ -e "/var/service/$name" ] ;;
	esac
}
enable() {
	case $backend in
	freebsd) service "$name" enable && enabled ;;
	openbsd) rcctl enable "$name" ;;
	netbsd) switch YES && enabled ;;
	systemd) systemctl enable -- "$name" ;;
	openrc) rc-update add "$name" default ;;
	sysv)
		if sr_have update-rc.d; then
			update-rc.d "$name" defaults && update-rc.d "$name" enable
		elif sr_have chkconfig; then
			chkconfig "$name" on
		else
			return 1 # plan has checked
		fi
		;;
	runit)
		for d in /etc/service /var/service; do
			if [ -d "$d" ]; then
				ln -s "/etc/sv/$name" "$d/$name"
				return
			fi
		done
		return 1
		;;
	esac
}
disable() {
	case $backend in
	freebsd) service "$name" disable && ! enabled ;;
	openbsd) rcctl disable "$name" ;;
	netbsd) switch NO && ! enabled ;;
	systemd) systemctl disable -- "$name" ;;
	openrc)
		for level in $(runlevels); do
			rc-update del "$name" "$level" || return 1
		done
		;;
	sysv)
		if sr_have update-rc.d; then update-rc.d "$name" disable; else chkconfig "$name" off; fi
		;;
	runit) rm -f "/etc/service/$name" "/var/service/$name" ;;
	esac
}
# masked: systemd refuses to start it, whoever asks.
masked() {
	[ "$backend" = systemd ] || return 1
	case $(systemctl is-enabled -- "$name" 2>/dev/null || :) in masked | masked-runtime) return 0 ;; esac
	return 1
}
# hidden: a unit file in /etc that systemd does not run, because it had loaded
# one of a package when the file was written: it does not ask for a reload then.
hidden() {
	unit=$name
	case $unit in *.*) ;; *) unit=$unit.service ;; esac
	[ -f "/etc/systemd/system/$unit" ] && [ ! -L "/etc/systemd/system/$unit" ] || return 1
	case $(systemctl show -p FragmentPath -- "$name" 2>/dev/null) in
	"FragmentPath=/etc/systemd/system/$unit") return 1 ;;
	esac
}
# start: an rc.d script may exit with 0 although the service did not come up.
start() {
	sr_service "$name" start || return 1
	case $backend in
	*bsd)
		for _ in 1 2 3 4 5; do
			! active "$name" || return 0
			sleep 1
		done
		echo "$name does not run after its start" >&2
		return 1
		;;
	esac
}

# mask: a unit that does not exist can be masked too, so that nothing brings it.
mask() {
	! enabled || disable || return 1
	[ "$state" != stopped ] || ! active "$name" || sr_service "$name" stop || return 1
	systemctl mask -- "$name"
}

plan() {
	if [ "$reload" = 1 ]; then
		if [ "$backend" != systemd ]; then
			sr_fail "daemon_reload is for systemd, and this host runs $backend" precondition
		fi
		if systemctl show -p NeedDaemonReload -- "$name" 2>/dev/null | grep -q yes || hidden; then
			change "reload the units" systemctl daemon-reload
		fi
	fi
	if [ "$mask" = true ] && [ "$backend" != systemd ]; then
		sr_fail "masked is for systemd, and this host runs $backend" unsupported
	fi
	if [ "$mask" = false ] && masked; then
		change "$name: masked -> unmasked" systemctl unmask -- "$name"
	fi
	if [ "$mask" = true ]; then
		# stopped and disabled first: a masked unit can be neither
		if ! masked; then
			change "$name: unmasked -> masked" mask
		elif [ "$state" = stopped ] && active "$name"; then
			change "$name: started -> stopped" sr_service "$name" stop
		fi
		return 0
	fi
	if ! known "$name" && ! masked; then
		# a mask may have hidden nothing, as masked = true allows
		[ "$mask" != false ] || [ "$backend" != systemd ] || [ -n "$enabled$state" ] || return 0
		unmet precondition "there is no service $name on this host ($backend)"
		sr_changed # check mode: what brings it may come earlier in the course
		return 0
	fi
	case $enabled in
	true | false)
		have=false
		! enabled || have=true
		if [ "$have" != "$enabled" ]; then
			[ "$backend" != sysv ] || need "enabling a service" "" update-rc.d chkconfig
			if [ "$enabled" = true ]; then
				change "$name: disabled -> enabled" enable
			else
				change "$name: enabled -> disabled" disable
			fi
		fi
		;;
	esac
	case $state in
	started) active "$name" || change "$name: stopped -> started" start ;;
	stopped) ! active "$name" || change "$name: started -> stopped" sr_service "$name" stop ;;
	esac
}
converge plan
sr_emit out backend "$backend"
if known "$name" && active "$name"; then sr_emit out active true; else sr_emit out active false; fi
if known "$name" && enabled; then sr_emit out enabled true; else sr_emit out enabled false; fi
if masked; then sr_emit out masked true; else sr_emit out masked false; fi

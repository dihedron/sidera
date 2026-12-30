#!/usr/bin/env bash
# The lab of the soak of "sidera serve" (.specs/sidera-serve-soak.md): three
# machines of PostgreSQL, a load balancer, two web processes, three workers, a
# Git server and sixteen targets, in an LXD project of their own.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")"
PROJECT=sidera-serve-lab
NET=10.242.0
STATE=.state
DEBIAN=images:debian/13
ALPINE=images:alpine/3.23
# a run has two targets to itself (a lease), so eight runs need sixteen
ON_DEBIAN=(1 2 3 7 8 9 10 11)
ON_ALPINE=(4 5 6 12 13 14 15 16)
TARGETS=("${ON_DEBIAN[@]/#/t}" "${ON_ALPINE[@]/#/t}")
: "${SIDERA:=sidera}"

usage() {
	cat <<USAGE
usage: serve.sh <command>

  up DEB       everything, with sidera from this package; the plugin lxd must
               be pinned in sidera.lock
  upgrade DEB  another package on the web and worker machines
  test         the checks of the soak, each with a failure that is planted
  rehearse     30 minutes, with every fault once
  run          the soak, for SOAK_HOURS (default 8)
  down         remove all of it

settings: SIDERA (the program), SOAK_HOURS, SOAK_SEED
USAGE
}
die() {
	printf 'error: %s\n' "$*" >&2
	exit 1
}
# lxc reads YAML from standard input when it is not a terminal
lxp() { lxc --project "$PROJECT" "$@" </dev/null; }
inside() { lxp exec "$1" -- sh -euc "$2"; }
# put MACHINE FILE PATH OWNER MODE
put() {
	lxc --project "$PROJECT" file push -q -p "$2" "$1$3" </dev/null
	inside "$1" "chown $4 $3 && chmod $5 $3"
}

# machine NAME ADDRESS IMAGE MEMORY
machine() {
	! lxp info "$1" >/dev/null 2>&1 || return 0
	if [[ "$3" == base ]]; then
		lxp copy base "$1" -c limits.memory="$4"
	else
		lxp init "$3" "$1" -s "$PROJECT" -c limits.memory="$4" >/dev/null
	fi
	lxp config device remove "$1" eth0 >/dev/null 2>&1 || true
	lxp config device add "$1" eth0 nic network=sr-serve name=eth0 ipv4.address="$NET.$2" >/dev/null
	lxp start "$1"
}
# online MACHINE: its address is there
online() {
	timeout 90 bash -c 'until lxc --project "$1" exec "$2" -- sh -c "ip -4 addr show eth0 | grep -q 10.242" </dev/null 2>/dev/null; do sleep 1; done' - "$PROJECT" "$1" || die "$1 has no address"
}

keys() {
	local d=$STATE/pki
	mkdir -p "$d"
	[[ -f $d/ssh ]] || ssh-keygen -q -t ed25519 -N '' -C soak -f "$d/ssh"
	[[ -f $d/state.key ]] || openssl rand -base64 32 >"$d/state.key"
	[[ -f $d/ca.key ]] || openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 30 -subj "/CN=soak CA" -addext keyUsage=critical,keyCertSign,cRLSign -keyout "$d/ca.key" -out "$d/ca.crt" 2>/dev/null
	[[ -f $d/serve.pem ]] || certificate
	[[ -f $d/hook.secret ]] || openssl rand -base64 32 >"$d/hook.secret"
	[[ -f $d/hook.crt ]] || issue hook "$NET.1"
}
# issue NAME ADDRESS: a certificate for an address
issue() {
	local d=$STATE/pki
	openssl req -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -subj "/CN=$1" -keyout "$d/$1.key" -out "$d/$1.csr" 2>/dev/null
	openssl x509 -req -in "$d/$1.csr" -CA "$d/ca.crt" -CAkey "$d/ca.key" -CAcreateserial -days 20 \
		-extfile <(printf "subjectAltName=IP:%s\nauthorityKeyIdentifier=keyid\nkeyUsage=critical,digitalSignature\n" "$2") -out "$d/$1.crt" 2>/dev/null
}
# certificate makes a new one for the load balancer
certificate() {
	local d=$STATE/pki
	issue serve "$NET.20"
	cat "$d/serve.crt" "$d/serve.key" >"$d/serve.pem"
}

up() {
	local deb="$1" d=$STATE/pki i m
	umask 077
	mkdir -p "$STATE"
	lxc storage show "$PROJECT" >/dev/null 2>&1 </dev/null || lxc storage create "$PROJECT" zfs source="data/$PROJECT" </dev/null
	"$SIDERA" course apply -o plain database.star >"$STATE/database.log" 2>&1 || die "the database: see $STATE/database.log"
	keys
	if ! lxp info base >/dev/null 2>&1; then
		lxp init "$DEBIAN" base -s "$PROJECT" >/dev/null
		lxp config device add base eth0 nic network=sr-serve name=eth0 >/dev/null
		lxp start base
		online base
		inside base 'export DEBIAN_FRONTEND=noninteractive; apt-get -qq update; apt-get -qq install -y openssh-server git curl ca-certificates rsyslog haproxy iptables iproute2 procps >/dev/null; systemctl disable -q --now haproxy ssh; rm -f /etc/ssh/ssh_host_*'
		lxp stop base
	fi
	machine lb 20 base 128MiB
	machine web1 21 base 256MiB
	machine web2 22 base 256MiB
	for i in 1 2 3; do machine "wk$i" "3$i" base 768MiB; done
	machine git 40 base 128MiB
	for i in "${ON_DEBIAN[@]}"; do machine "t$i" $((50 + i)) base 128MiB; done
	for i in "${ON_ALPINE[@]}"; do machine "t$i" $((50 + i)) "$ALPINE" 128MiB; done
	for m in lb web1 web2 wk1 wk2 wk3 git "${TARGETS[@]}"; do online "$m"; done

	: >"$STATE/known_hosts"
	for m in git "${TARGETS[@]}"; do
		if [[ " ${ON_ALPINE[*]/#/t} " == *" $m "* ]]; then
			inside "$m" 'apk add -q openssh; rc-update -q add sshd; mkdir -p -m 700 /root/.ssh; ssh-keygen -A >/dev/null; rc-service -q sshd start || true'
		else
			inside "$m" 'ssh-keygen -A >/dev/null; systemctl enable -q --now ssh; mkdir -p -m 700 /root/.ssh'
		fi
		put "$m" "$d/ssh.pub" /root/.ssh/authorized_keys root 600
		i=$(lxp config device get "$m" eth0 ipv4.address)
		echo "$i $(inside "$m" 'cut -d" " -f1,2 /etc/ssh/ssh_host_ed25519_key.pub')" >>"$STATE/known_hosts"
	done
	inside git 'id git >/dev/null 2>&1 || useradd -m git; install -d -m 700 -o git /home/git/.ssh; install -m 600 -o git /root/.ssh/authorized_keys /home/git/.ssh/authorized_keys; test -d /home/git/ops.git || runuser -u git -- git init -q --bare -b main /home/git/ops.git'
	push_project first

	put lb "$d/serve.pem" /etc/haproxy/serve.pem root 600
	put lb files/haproxy.cfg /etc/haproxy/haproxy.cfg root 644
	inside lb 'systemctl enable -q haproxy; systemctl restart haproxy'
	upgrade "$deb"
	for m in wk1 wk2 wk3; do
		inside "$m" 'install -d /etc/sidera; install -d -m 700 -o sidera-worker /etc/sidera/worker; install -d -m 700 -o sidera-worker -g sidera-worker /var/lib/sidera/.ssh'
		put "$m" secrets/patroni-pg/ca.crt /etc/sidera/pg-ca.crt root 644
		put "$m" "$d/ca.crt" /etc/sidera/hook-ca.crt root 644
		put "$m" files/worker.yaml /etc/sidera/worker.yaml root 644
		put "$m" secrets/sidera.password /etc/sidera/worker/password sidera-worker 600
		put "$m" "$d/state.key" /etc/sidera/worker/state.key sidera-worker 600
		put "$m" "$d/hook.secret" /etc/sidera/worker/hook sidera-worker 600
		put "$m" "$d/ssh" /var/lib/sidera/.ssh/id_ed25519 sidera-worker 600
		put "$m" "$STATE/known_hosts" /var/lib/sidera/.ssh/known_hosts sidera-worker 600
		inside "$m" 'systemctl enable -q sidera-worker; systemctl restart sidera-worker'
	done
	if [[ ! -s $STATE/first ]]; then
		sleep 3
		inside wk1 'runuser -u sidera-worker -- sidera serve --role worker --config /etc/sidera/worker.yaml --first-user' |
			sed -n 's/.*password \([^ ]*\)$/\1/p' >"$STATE/first"
	fi
	for m in web1 web2; do
		inside "$m" 'install -d /etc/sidera; install -d -m 700 -o sidera-web /etc/sidera/web'
		put "$m" secrets/patroni-pg/ca.crt /etc/sidera/pg-ca.crt root 644
		put "$m" files/web.yaml /etc/sidera/web.yaml root 644
		put "$m" secrets/sidera_web.password /etc/sidera/web/password sidera-web 600
		inside "$m" 'systemctl enable -q sidera-web; systemctl restart sidera-web'
	done
	timeout 30 bash -c 'until curl -fsS --cacert "$1" "https://$2.20/healthz"; do sleep 1; done' - "$d/ca.crt" "$NET" || die "the pages do not answer"
}

# upgrade DEB: the package on the machines of the server
upgrade() {
	local m
	[[ -f "$1" ]] || die "no package $1"
	for m in web1 web2 wk1 wk2 wk3; do
		put "$m" "$1" /root/sidera.deb root 644
		# shellcheck disable=SC2016 # it expands inside
		inside "$m" 'dpkg -i --force-downgrade /root/sidera.deb >/dev/null; for u in sidera-web sidera-worker; do ! systemctl -q is-active $u || systemctl restart $u; done'
	done
}

# push_project MESSAGE: what is in project/ is the newest commit
push_project() {
	local w
	w=$(mktemp -d)
	export GIT_SSH_COMMAND="ssh -i $PWD/$STATE/pki/ssh -o IdentitiesOnly=yes -o UserKnownHostsFile=$PWD/$STATE/known_hosts"
	git clone -q "ssh://git@$NET.40/home/git/ops.git" "$w/ops" 2>/dev/null
	cp project/* "$w/ops/"
	cp "$STATE/pki/ca.crt" "$w/ops/ca.pem"
	if [[ -n "${REVISION:-}" ]]; then sed -i "s/^REVISION = .*/REVISION = $REVISION/" "$w/ops/main.star"; fi
	git -C "$w/ops" add -A
	git -C "$w/ops" diff --cached --quiet || {
		git -C "$w/ops" -c user.name=soak -c user.email=soak@example.org commit -qm "$1"
		git -C "$w/ops" push -q origin HEAD:main
	}
	git -C "$w/ops" rev-parse HEAD
	rm -rf "${w:?}"
}

down() {
	local m
	for m in base lb web1 web2 wk1 wk2 wk3 git "${TARGETS[@]}"; do ! lxp info "$m" >/dev/null 2>&1 || lxp delete -f "$m"; done
	"$SIDERA" course apply -o plain -p project="$PROJECT" teardown.star
	lxc storage delete "$PROJECT" </dev/null
	rm -rf "$STATE" secrets fleet.star
}

case "${1:-}" in
up) up "${2:?up: which package?}" ;;
upgrade) upgrade "${2:?upgrade: which package?}" ;;
certificate) certificate ;;
push) push_project "${2:-another}" ;;
test) python3 -m unittest -q soak_test ;;
rehearse) exec python3 soak.py --minutes 30 --every-fault ;;
run) exec python3 soak.py --minutes $((${SOAK_HOURS:-8} * 60)) ${SOAK_SEED:+--seed "$SOAK_SEED"} ;;
down) down ;;
*) usage && [[ "${1:-help}" =~ ^(help|-h|--help)$ ]] ;;
esac

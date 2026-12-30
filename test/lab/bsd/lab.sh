#!/usr/bin/env bash
# The BSD part of the sidera lab: FreeBSD, OpenBSD and NetBSD in LXD virtual
# machines of a project of their own. See .specs/sidera-lab.md, section 6.
# LXD has no agent on a BSD, so image.py records the SSH host keys when it makes
# the images, and this script writes the fleet.
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")"
REPO_DIR="$(cd ../../.. && pwd)"
NAME="${LAB_BSD_NAME:-sidera-bsd}" # of the project and the pool, and the tag
NETWORK=sr-bsd
SUBNET="${LAB_BSD_SUBNET:-10.243.0}"        # the first three parts of a /24
DRIVER="${LAB_BSD_STORAGE_DRIVER:-dir}"     # as LAB_STORAGE_DRIVER of ../lab.env
SOURCE="${LAB_BSD_STORAGE_SOURCE:-}"        # as LAB_STORAGE_SOURCE
STATE="$(realpath -m "${LAB_BSD_STATE_DIR:-.state}")" # 15 GiB: images and keys
SYSTEMS=(freebsd openbsd netbsd)

usage() {
	cat <<USAGE
usage: lab.sh <command>

  images             make the disk images that are missing, once: five minutes
  up                 images, then the machines
  reset [NAME...]    make the machines, or some, again from their images
  test [-run REGEX]  reset, then run the engine's tests against the machines
  ssh NAME [CMD]     a root shell, or a command
  down               remove the machines, the network and the pool; keeps the
                     images in ${STATE}

settings, in the environment: LAB_BSD_NAME, LAB_BSD_SUBNET, LAB_BSD_STATE_DIR,
LAB_BSD_STORAGE_DRIVER and LAB_BSD_STORAGE_SOURCE
USAGE
}
die() {
	printf 'error: %s\n' "$*" >&2
	exit 1
}
# lxc reads YAML from standard input when it is not a terminal
lxc() { command lxc "$@" </dev/null; }
lxd() { lxc --project "$NAME" "$@"; }
# ours KIND: the object with our name is this lab's.
ours() { [[ "$(lxc "$1" get "$2" user.sidera-bsd 2>/dev/null)" == yes ]]; }
address() {
	local i
	for i in "${!SYSTEMS[@]}"; do [[ "${SYSTEMS[i]}" != "$1" ]] || echo "$SUBNET.$((i + 11))"; done
}

images() {
	local tool s pids=()
	for tool in qemu-system-x86_64 qemu-img genisoimage python3 lxc; do
		command -v "$tool" >/dev/null || die "$tool not found: install it"
	done
	mkdir -p "$STATE" && chmod 700 "$STATE"
	[[ -f "$STATE/id_ed25519" ]] || ssh-keygen -q -t ed25519 -N '' -C sidera-bsd -f "$STATE/id_ed25519"
	for s in "${SYSTEMS[@]}"; do
		[[ -f "$STATE/$s.qcow2" ]] && continue
		# LXD's copy of an older one has other host keys
		lxd image delete "$s" >/dev/null 2>&1 || true
		python3 image.py "$s" "$STATE" "$STATE/id_ed25519.pub" &
		pids+=($!)
	done
	for s in "${pids[@]}"; do wait "$s" || die "an image failed: see $STATE/*.log"; done
}

machine() {
	local s="$1"
	if ! lxd image info "$s" >/dev/null 2>&1; then
		printf 'architecture: x86_64\ncreation_date: %s\nproperties:\n  os: %s\n' "$(date +%s)" "$s" >"$STATE/$s.yaml"
		tar czf "$STATE/$s.tar.gz" -C "$STATE" --transform "s/$s.yaml/metadata.yaml/" "$s.yaml"
		lxd image import "$STATE/$s.tar.gz" "$STATE/$s.qcow2" --alias "$s" >/dev/null
	fi
	lxd info "$s" >/dev/null 2>&1 && return
	# NetBSD does not start with LXD's UEFI
	lxd init "$s" "$s" --vm -s "$NAME" -c security.secureboot=false -c security.csm=true -c limits.cpu=2 -c limits.memory=1GiB >/dev/null 2>&1
	lxd config device add "$s" eth0 nic network="$NETWORK" ipv4.address="$(address "$s")" >/dev/null
	lxd start "$s"
}

fleet() {
	local s key
	for s in "${SYSTEMS[@]}"; do
		read -r key <"$STATE/$s.keys"
		printf 'host("%s", address = "%s", user = "deploy", become = "doas", host_key = "%s")\n' "$s" "$(address "$s")" "$key"
	done >"$STATE/fleet.star"
	# for "lab.sh ssh": sidera reads the keys from the fleet
	for s in "${SYSTEMS[@]}"; do echo "$(address "$s") $(cat "$STATE/$s.keys")"; done >"$STATE/known_hosts"
}

up() {
	local s pids=()
	images
	if ! ours project "$NAME"; then
		! grep -q "^$SUBNET\.0/24" < <(ip -4 route) || die "$SUBNET.0/24 is already routed on this host: set LAB_BSD_SUBNET"
	fi
	ours storage "$NAME" || lxc storage create "$NAME" "$DRIVER" ${SOURCE:+source="$SOURCE"} user.sidera-bsd=yes
	ours network "$NETWORK" || lxc network create "$NETWORK" ipv4.address="$SUBNET.1/24" ipv4.nat=true ipv6.address=none user.sidera-bsd=yes
	ours project "$NAME" || lxc project create "$NAME" -c user.sidera-bsd=yes
	for s in "${SYSTEMS[@]}"; do machine "$s" & pids+=($!); done
	for s in "${pids[@]}"; do wait "$s" || die "a machine failed"; done
	fleet
	for s in "${SYSTEMS[@]}"; do
		timeout 180 sh -c 'until nc -z -w 2 "$1" 22; do sleep 1; done' - "$(address "$s")" || die "$s does not answer: lxc --project $NAME console $s"
	done
	echo "the machines are up"
}

drop() {
	local s
	for s; do
		[[ -n "$(address "$s")" ]] || die "no machine $s: ${SYSTEMS[*]}"
		! lxd info "$s" >/dev/null 2>&1 || lxd delete "$s" --force
	done
}

command="${1:-help}"
(($#)) && shift
case "$command" in
images) images ;;
up) up ;;
reset)
	(($#)) || set -- "${SYSTEMS[@]}"
	drop "$@"
	up
	;;
test)
	drop "${SYSTEMS[@]}"
	up
	mkdir -p .state && [[ "$STATE" -ef .state ]] || cp "$STATE/fleet.star" .state/
	cd "$REPO_DIR"
	SIDERA_LAB="$STATE" SIDERA_LAB_PROJECT=../../test/lab/bsd SIDERA_LAB_GATEWAY="$SUBNET.1" \
		go test -count=1 -tags lab -v -timeout 30m ./internal/lab -run "${2:-TestMachines\$}"
	;;
ssh)
	s="${1:?ssh: which machine?}"
	shift
	exec ssh -i "$STATE/id_ed25519" -o IdentitiesOnly=yes -o UserKnownHostsFile="$STATE/known_hosts" "root@$(address "$s")" "$@"
	;;
down)
	ours project "$NAME" || die "there is no lab $NAME"
	drop "${SYSTEMS[@]}"
	for s in "${SYSTEMS[@]}"; do ! lxd image info "$s" >/dev/null 2>&1 || lxd image delete "$s"; done
	lxc project delete "$NAME"
	! ours network "$NETWORK" || lxc network delete "$NETWORK"
	! ours storage "$NAME" || lxc storage delete "$NAME"
	;;
help | -h | --help) usage ;;
*) usage >&2 && exit 2 ;;
esac

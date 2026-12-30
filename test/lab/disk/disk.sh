#!/usr/bin/env bash
# The lab of the operations of disk (.specs/sidera-disks.md, section 7): LXD virtual
# machines with three spare disks each. They never run on the controller, nor in
# containers, which would see its disks. See "disk.sh help".
set -euo pipefail

DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
STATE=$DIR/.state
PROJECT=sidera-disk
NETWORK=${LAB_NETWORK:-sr-lab} # of test/lab
POOL=${LAB_POOL:-sidera-lab}   # of test/lab
MEMORY=${LAB_MEMORY:-1GiB}
SIDERA=${SIDERA:-$DIR/../../../dist/sidera}

APT="lvm2, xfsprogs, mdadm, cryptsetup-bin, fdisk, openssh-server, sudo"
DNF="lvm2, xfsprogs, mdadm, cryptsetup, util-linux, openssh-server, sudo"
APK="blkid, wipefs, lsblk, findmnt, losetup, sfdisk, flock, lvm2, e2fsprogs, e2fsprogs-extra, xfsprogs, xfsprogs-extra, mdadm, cryptsetup, coreutils, bash, openssh-server, openssh-sftp-server, sudo"
declare -A IMAGE=([debian13]=images:debian/13/cloud [ubuntu24]=ubuntu:24.04 [ubuntu26]=ubuntu:26.04 [alma9]=images:almalinux/9/cloud [rocky10]=sidera-rocky10 [alpine]=images:alpine/3.23/cloud)
declare -A PACKAGES=([debian13]=$APT [ubuntu24]=$APT [ubuntu26]=$APT [alma9]=$DNF [rocky10]=$DNF [alpine]=$APK)

usage() {
	cat <<USAGE
usage: disk.sh test [NAME...]   try the operations on each machine in turn, on a new one
       disk.sh down             remove the machines and the project
       disk.sh help             this text

machines: ${!IMAGE[*]} (default: all). They use the network and the pool of
test/lab (lab.sh up); rocky10 needs its image (rocky10.sh).
settings: SIDERA (the binary), LAB_NETWORK, LAB_POOL, LAB_MEMORY
USAGE
}

die() {
	printf 'error: %s\n' "$*" >&2
	exit 1
}
lxd() { lxc --project "$PROJECT" "$@" </dev/null; }
on() { lxd exec "$1" -- sh -c "$2"; }

# course NAME FUNCTION [ARG...] prints what the function returned
course() {
	local name=$1 function=$2 out
	shift 2
	out=$("$SIDERA" course apply --no-lease -f "$STATE/$name.star" -o plain "$@" "$DIR/disk.star:$function" 2>&1) || {
		tail -n 1 <<<"$out"
		return 1
	}
	sed -n 's/.* run\.end .*main=//p' <<<"$out"
}

ready() {
	for _ in $(seq 60); do
		if on "$1" 'cloud-init status --wait >/dev/null 2>&1; command -v lvm >/dev/null && pgrep sshd >/dev/null' 2>/dev/null; then return; fi
		sleep 2
	done
	die "$1 did not get ready"
}

up() {
	local name=$1 address key data
	data=$(sed -e "s|@PACKAGES@|${PACKAGES[$name]}|" -e "s|@KEY@|$(cat "$STATE/id.pub")|" "$DIR/user-data.yaml")
	lxd init "${IMAGE[$name]}" "disk-$name" --vm -s "$POOL" -n "$NETWORK" -d root,size=12GiB -c limits.cpu=2 -c "limits.memory=$MEMORY" \
		-c security.secureboot=false -c "cloud-init.user-data=$data" >/dev/null
	for d in a b c; do
		lxd storage volume create "$POOL" "disk-$name-$d" --type block size=2GiB >/dev/null
		lxd config device add "disk-$name" "data$d" disk "pool=$POOL" "source=disk-$name-$d" >/dev/null
	done
	lxd start "disk-$name"
	ready "disk-$name"
	address=$(lxd list "disk-$name" -f csv -c 4 | grep -oE '([0-9]+\.){3}[0-9]+' | head -n 1)
	key=$(on "disk-$name" 'cut -d" " -f1,2 /etc/ssh/ssh_host_ed25519_key.pub')
	printf 'group("disk")\nhost("%s", address = "%s", user = "root", ssh_key = secret("file:%s"), host_key = "%s", groups = ["disk"])\n' \
		"$name" "$address" "$STATE/id" "$key" >"$STATE/$name.star"
}

# expect WHAT WANT GOT
expect() {
	[[ "$3" == "$2" ]] || die "$1: want $2, got $3"
	printf '  ok    %s\n' "$1"
}

try() {
	local name=$1 vm=disk-$1 all none before after got
	all=$(printf 'true,%.0s' {1..12}) none=$(printf 'false,%.0s' {1..12})
	printf '%s\n' "$name"
	up "$name"
	expect "a new disk" "[${all%,}]" "$(course "$name" flow)"
	expect "a second time" "[${none%,}]" "$(course "$name" flow)"

	for f in cases.sh killer.sh empty.sh; do lxc --project "$PROJECT" file push -q "$DIR/$f" "$vm/root/$f"; done
	before=$(lxd exec "$vm" -- bash /root/cases.sh make)
	expect "18 cases with data are refused" 72 "$(course "$name" refuse)"
	after=$(lxd exec "$vm" -- bash /root/cases.sh sums)
	expect "their checksums" "$before" "$after"

	# half a table or half a file system is refused, as nobody can tell it from data
	for round in $(seq 20); do
		lxd exec "$vm" -- bash /root/killer.sh 2 >"$STATE/$name.killed" &
		for _ in 1 2 3; do course "$name" kill >/dev/null || true; done
		wait $!
		if ! got=$(course "$name" kill); then
			[[ "$got" == *"is not empty: "* ]] || die "round $round of the kills: $got"
		fi
		on "$vm" 'sh /root/empty.sh' >/dev/null 2>&1 || true
	done
	printf '  ok    20 rounds of kills\n'

	on "$vm" 'echo keep >/srv/pg/f; echo keep >/srv/log/f; sync'
	lxd stop "$vm"
	for d in a b; do
		# LXD may hold it for a moment after the stop
		for _ in 1 2 3 4 5; do if lxd storage volume set "$POOL" "$vm-$d" size=3GiB 2>/dev/null; then break; fi; sleep 3; done
	done
	lxd start "$vm"
	ready "$vm"
	expect "mounted after a restart" 3 "$(on "$vm" 'grep -c " /srv/" /proc/mounts')"
	got=$(course "$name" flow)
	[[ "$got" == *true* ]] || die "larger disks: nothing grew"
	expect "larger, and a second time" "[${none%,}]" "$(course "$name" flow)"
	expect "the data is there" "keep keep" "$(on "$vm" 'cat /srv/pg/f /srv/log/f' | paste -sd' ')"
	got=$(course "$name" flow -p share=30%) && die "a smaller volume was not refused"
	[[ "$got" == *"could cut off data"* ]] || die "a smaller volume: $got"
	printf '  ok    a smaller volume is refused\n'
	lxd stop "$vm" --force
}

remove() {
	lxd delete --force "$1" >/dev/null 2>&1 || true
	for d in a b c; do lxd storage volume delete "$POOL" "$1-$d" >/dev/null 2>&1 || true; done
}

case ${1:-help} in
test)
	shift
	[[ -x "$SIDERA" ]] || die "no $SIDERA: run make, or set SIDERA"
	mkdir -p "$STATE"
	[[ -f "$STATE/id" ]] || ssh-keygen -q -t ed25519 -N '' -f "$STATE/id"
	lxc project show "$PROJECT" >/dev/null 2>&1 </dev/null || lxc project create "$PROJECT" -c features.images=false >/dev/null </dev/null
	[[ $# -gt 0 ]] || set -- "${!IMAGE[@]}"
	for name; do [[ -n "${IMAGE[$name]:-}" ]] || die "no machine $name: ${!IMAGE[*]}"; done
	for name; do
		remove "disk-$name"
		try "$name"
	done
	;;
down)
	for name in "${!IMAGE[@]}"; do remove "disk-$name"; done
	lxc project delete "$PROJECT" </dev/null
	;;
*) usage ;;
esac

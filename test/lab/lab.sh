#!/usr/bin/env bash
# The sidera lab: LXD virtual machines, one of each family, that courses and
# tests act on over SSH. See .specs/sidera-lab.md and "lab.sh help". The
# courses lab.star, baseline.star, reset.star and down.star make and remove the
# lab with the LXD plugin; this script checks the host and calls them.
# Borrowed from the labs of ligo, veho and lxd-spiffe: the settings, the output
# helpers, the LXD objects and their tag, the preflight and the snapshots.
# shellcheck disable=SC2015 # "check && ok || fail": ok does not fail
set -euo pipefail

LAB_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_DIR="$(cd "$LAB_DIR/../.." && pwd)"
TAG=user.sidera-lab

usage() {
	cat <<USAGE
usage: lab.sh <command> [options]

  preflight          check that this machine can run the lab
  up                 build the lab, or complete a partial one, prepare the
                     machines with sidera itself (prepare.star) and save
                     the baseline
  down               destroy the lab, after confirmation
  status             show the machines
  test [-run REGEX]  reset, then run the engine's tests against the machines
  course ARGS        sidera course ARGS in this directory
  reset [NAME...]    return the machines, or some, to the baseline: those with
                     a snapshot in machines.star from it, the others made again
  stop / start       stop the machines cleanly / start them as they were
  ssh NAME [CMD]     a root shell, or a command, through LXD's agent
  help               this text

settings: lab.env, overridden by lab.local.env and the environment
USAGE
}

# --- Settings and output ------------------------------------------------------

load_settings() {
	local name pair saved=()
	for name in $(compgen -A export LAB_); do saved+=("$name=${!name}"); done
	# shellcheck source=lab.env
	source "$LAB_DIR/lab.env"
	if [[ -f "$LAB_DIR/lab.local.env" ]]; then
		# shellcheck disable=SC1091
		source "$LAB_DIR/lab.local.env"
	fi
	for pair in "${saved[@]}"; do printf -v "${pair%%=*}" '%s' "${pair#*=}"; done
	[[ "$LAB_STATE_DIR" = /* ]] || LAB_STATE_DIR="$LAB_DIR/$LAB_STATE_DIR"
}

section() { printf '\n%s\n' "$*"; }
info() { printf '        %s\n' "$*"; }
die() {
	printf 'error: %s\n' "$*" >&2
	exit 1
}
CHECK_FAILS=0
ok() { printf '  ok    %s\n' "$*"; }
fail() {
	printf '  fail  %s\n' "$*"
	CHECK_FAILS=$((CHECK_FAILS + 1))
}

# --- The machines -------------------------------------------------------------

names() { tr ' ' '\n' <<<"$LAB_MACHINES" | cut -d= -f1; }

# --- LXD ----------------------------------------------------------------------

# lxc: the snap's command, or the program inside the snap where snaps cannot
# start (a session without capabilities). Never reads standard input unless
# LAB_STDIN is set: some commands take YAML from it.
LXC=(command lxc) # not the function below
find_lxc() {
	command lxc query /1.0 >/dev/null 2>&1 </dev/null && return
	[[ -x /snap/lxd/current/bin/lxc ]] || return 0
	export LXD_DIR=/var/snap/lxd/common/lxd
	LXC=(/snap/lxd/current/bin/lxc)
}
lxc() { if [[ -n "${LAB_STDIN:-}" ]]; then "${LXC[@]}" "$@"; else "${LXC[@]}" "$@" </dev/null; fi; }
lxd() { lxc --project "$LAB_PROJECT" "$@"; }
running() { [[ "$(lxd list "^$1\$" -c s -f csv)" == RUNNING ]]; }
# ours KIND NAME: the object is the lab's.
ours() { [[ "$(lxc "$1" get "$2" "$TAG" 2>/dev/null)" == yes ]]; }

preflight() {
	section "Preflight"
	local tool kind name what mem disk dir
	[[ "$(uname -sm)" == "Linux x86_64" ]] && ok "Linux on x86-64" || fail "the lab needs Linux on x86-64, not $(uname -sm)"
	[[ -r /dev/kvm && -w /dev/kvm ]] && ok "/dev/kvm usable" || fail "/dev/kvm missing or not usable: enable virtualization, and join the kvm group"
	for tool in curl jq go ssh-keygen sidera; do
		command -v "$tool" >/dev/null && ok "$tool" || fail "$tool not found: install it"
	done
	if ! lxc query /1.0 >/dev/null 2>&1; then
		fail "cannot reach LXD: install it (sudo snap install lxd --channel=5.21/stable), and join the lxd group (sudo usermod -aG lxd $(id -un), then log in again)"
		die "preflight: $CHECK_FAILS check(s) failed"
	fi
	what="$(lxc query /1.0 | jq -r .environment.server_version)"
	[[ "$(printf '%s\n5.21\n' "$what" | sort -V | head -1)" == 5.21 ]] && ok "LXD $what" || fail "LXD $what: the lab needs 5.21 or later"
	while read -r kind name; do
		if ! lxc "$kind" show "$name" >/dev/null 2>&1; then
			ok "$kind $name will be created"
		elif ours "$kind" "$name"; then
			ok "$kind $name is the lab's"
		else
			fail "$kind $name exists and is not the lab's: choose another name in lab.local.env"
		fi
	done <<<"storage $LAB_STORAGE_POOL
network $LAB_NETWORK
project $LAB_PROJECT"
	if ! ours network "$LAB_NETWORK" && grep -qx "$LAB_SUBNET" < <(ip -4 route | awk '{ print $1 }'); then
		fail "$LAB_SUBNET is already routed on this host: set LAB_SUBNET, and the addresses of machines.star"
	fi
	if ! ours project "$LAB_PROJECT"; then
		mem=$(($(awk '/MemAvailable/ { print $2 }' /proc/meminfo) / 1024))
		what=$(($(names | wc -l) * 1024 + 2048))
		((mem >= what)) && ok "memory: $what MiB needed, $mem MiB available" || fail "memory: $what MiB needed, $mem MiB available"
		dir="${LAB_STORAGE_SOURCE:-/var/snap/lxd/common/lxd}"
		if [[ "$dir" == /* ]]; then
			disk=$(($(df -Pk "$dir" | awk 'NR == 2 { print $4 }') / 1048576))
		else # a ZFS dataset: its pool's free space
			disk=$(($(zfs list -Hpo avail "${dir%%/*}") / 1073741824))
		fi
		# the pool stores the disks and the snapshots in full
		what=$((($(names | wc -l) + $(wc -w <<<"$LAB_SNAPSHOTS")) * ${LAB_DISK%GiB}))
		for name in $LAB_DATA_DISKS; do name="${name#*=}" what=$((what + ${name%GiB})); done
		for name in $LAB_LARGER_DISKS; do name="${name#*=}" what=$((what + ${name%GiB} - ${LAB_DISK%GiB})); done
		((disk >= what)) && ok "disk: $what GiB needed, $disk GiB free under $dir" || fail "disk: $what GiB needed, $disk GiB free under $dir: set LAB_STORAGE_SOURCE"
	fi
	if command -v sidera >/dev/null; then
		what="$(sidera version | awk 'NF { print $2; exit }')"
		[[ "$(printf '%s\nv0.13.0\n' "$what" | sort -V | head -1)" == v0.13.0 ]] && ok "sidera $what" || fail "sidera $what: the lab needs v0.13.0 or later"
		awk '$1 == "lxd" && $3 == "ok" { found = 1 } END { exit !found }' < <(cd "$LAB_DIR" && sidera plugin list 2>/dev/null) &&
			ok "the LXD plugin of sidera.lock" ||
			fail "the lab's courses do not load: install the LXD plugin (README.md, Plugins), then run sidera plugin list here"
	fi
	((CHECK_FAILS == 0)) || die "preflight: $CHECK_FAILS check(s) failed"
}

stop_all() {
	local name
	for name in $(names); do
		! running "$name" || lxd stop "$name" --timeout 60 || lxd stop "$name" --force
	done
}

# lab_course COURSE [ARGS]: one of the lab's courses, by the sidera on the PATH
# (a release, not the code under test), with the settings of lab.env.
lab_course() {
	local course="$1"
	shift
	(cd "$LAB_DIR" && sidera course apply -o human "$course" -p project="$LAB_PROJECT" -p network="$LAB_NETWORK" \
		-p subnet="${LAB_SUBNET%.*}" -p pool="$LAB_STORAGE_POOL" -p pool_driver="$LAB_STORAGE_DRIVER" -p storage="$LAB_STORAGE_SOURCE" \
		-p cpus="$LAB_CPUS" -p memory="$LAB_MEMORY" -p disk="$LAB_DISK" "$@")
}

require_lab() { [[ -f "$LAB_STATE_DIR/id_ed25519" ]] && lxc project show "$LAB_PROJECT" >/dev/null 2>&1 || die "the lab is not built: run lab.sh up"; }

course() {
	(cd "$REPO_DIR" && go build -o "$LAB_STATE_DIR/sidera" ./cmd/sidera)
	(cd "$LAB_DIR" && "$LAB_STATE_DIR/sidera" course "$@")
}

# --- Commands -----------------------------------------------------------------

cmd_up() {
	preflight
	mkdir -p "$LAB_STATE_DIR" && chmod 700 "$LAB_STATE_DIR"
	[[ -f "$LAB_STATE_DIR/id_ed25519" ]] || ssh-keygen -q -t ed25519 -N '' -C sidera-lab -f "$LAB_STATE_DIR/id_ed25519"
	section "Machines"
	"$LAB_DIR/rocky10.sh"
	lab_course lab.star
	section "Preparation"
	course apply -o human prepare.star
	lab_course baseline.star
	lab_course lab.star
	section "The lab is up"
}

cmd_reset() {
	require_lab
	local only
	only="$(printf '%s\n' "$@" | jq -Rsc 'split("\n") | map(select(. != ""))')"
	lab_course reset.star -p only="$only"
	cmd_up
	info "${*:-the machines} back to the baseline"
}

cmd_test() {
	cmd_reset
	cd "$REPO_DIR"
	SIDERA_LAB="$LAB_STATE_DIR" go test -count=1 -tags lab -v -timeout 60m ./internal/lab -run "${2:-TestMachines}"
}

cmd_down() {
	if [[ "$LAB_ASSUME_YES" != yes ]]; then
		local answer
		read -r -p "Destroy the sidera lab (machines, network, project, pool, state)? [y/N] " answer
		[[ "$answer" == [yY]* ]] || die "cancelled"
	fi
	lab_course down.star -p destroy="$LAB_PROJECT"
	rm -rf "$LAB_STATE_DIR"
	info "the lab is gone"
}

main() {
	local command="${1:-help}" name
	(($#)) && shift
	load_settings
	find_lxc
	case "$command" in
	preflight) preflight ;;
	up) cmd_up ;;
	down) cmd_down ;;
	status) lxd list -c nsN4 -f compact ;;
	test) cmd_test "$@" ;;
	course) require_lab && course "$@" ;;
	reset) cmd_reset "$@" ;;
	stop) stop_all ;;
	start) require_lab && lab_course lab.star ;;
	ssh)
		name="${1:?ssh: which machine?}"
		shift
		(($#)) || set -- sh -l
		LAB_STDIN=1 lxd exec "$name" -- "$@"
		;;
	help | -h | --help) usage ;;
	*) usage >&2 && exit 2 ;;
	esac
}

main "$@"

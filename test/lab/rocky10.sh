#!/usr/bin/env bash
# Makes the LXD image sidera-rocky10, once: Rocky Linux 10 for virtual machines.
# The image server of LXD has none. This takes the cloud image of Rocky Linux,
# starts it once to install LXD's agent, as the images of that server have it,
# and publishes the result. The lab of sidera-module-library uses it too.
#
#   test/lab/rocky10.sh
#
# That start has a storage pool of its own, which goes at the end, and no network.
set -euo pipefail

IMAGE=sidera-rocky10
FILE=Rocky-10-GenericCloud-Base-10.3-20261112.0.x86_64.qcow2
# of the file CHECKSUM next to it, which Release Engineering (Rocky Linux 10) signed
SHA256=68eae06d402c8b19e7dca06e85bdc43a3476089afa3ee20d93d0d43cf9871e9e
URL="${ROCKY10_URL:-https://dl.rockylinux.org/pub/rocky/10/images/x86_64}/$FILE"
VM=sidera-rocky10-build

lxc() { command lxc --project default "$@" </dev/null; }
# exists ALIAS: prints it if LXD has such an image.
exists() { lxc image alias list "$1" -f csv | cut -d, -f1 | { grep -xF "$1" || true; }; }

if [[ -n "$(exists "$IMAGE")" ]]; then exit 0; fi

work="$(mktemp -d)"
clean() {
	lxc delete -f "$VM" >/dev/null 2>&1 || true
	lxc image delete "$VM" >/dev/null 2>&1 || true
	lxc storage delete "$VM" >/dev/null 2>&1 || true
	rm -rf "$work"
}
trap clean EXIT

echo "downloading $URL"
curl -fsSL -o "$work/disk.qcow2" "$URL"
sha256sum -c --quiet <<<"$SHA256  $work/disk.qcow2"

cat >"$work/metadata.yaml" <<-YAML
	architecture: x86_64
	creation_date: $(date +%s)
	properties: {os: Rocky Linux, release: "10", description: "Rocky Linux 10, $FILE"}
YAML
tar -C "$work" -czf "$work/metadata.tar.gz" metadata.yaml
lxc image import --quiet "$work/metadata.tar.gz" "$work/disk.qcow2" --alias "$VM"

lxc storage create "$VM" dir >/dev/null

# LXD gives cloud-init its settings on a disk, as there is no agent yet
lxc init "$VM" "$VM" --quiet --vm --no-profiles -s "$VM" -c security.secureboot=false -c limits.memory=1GiB \
	-c cloud-init.user-data="$(cat "$(dirname "$0")/files/rocky10.yaml")" >/dev/null
lxc config device add --quiet "$VM" seed disk source=cloud-init:config
lxc start "$VM"
echo "installing LXD's agent"
for i in {1..60}; do
	if lxc exec "$VM" -- true 2>/dev/null; then break; fi
	((i < 60)) || { echo "$VM: no agent after 3 minutes: lxc console $VM --show-log" >&2 && exit 1; }
	sleep 3
done
lxc exec "$VM" -- cloud-init status --wait >/dev/null

# a machine made from the image is a new one: its own keys, users and name
lxc exec "$VM" -- sh -c 'userdel -rf rocky; rm -f /etc/ssh/ssh_host_* /etc/sudoers.d/90-cloud-init-users; cloud-init clean --logs --seed --machine-id; sync'
lxc stop "$VM" --timeout 60
lxc config device remove --quiet "$VM" seed
lxc publish "$VM" --alias "$IMAGE" description="Rocky Linux 10 with LXD's agent, from $FILE" >/dev/null
echo "image $IMAGE is there"

# A module that makes virtual machines on LXD from a YAML file

- **Status:** Implemented in the library's 0.11.0, 2026-12-27
- **Repository:** `sidera-module-library`, directory `lxd-nodes/`; the engine and the plugin `lxd` need no change
- **Related specs:** `sidera-lxd-plugin.md`, `sidera-module-tools.md`

## 1. Goal

One YAML file describes machines. The module makes them in parallel, waits until each accepts SSH, and gives back what is needed to work on them: host values for the same run, and a fleet file for later ones. The library's lab does this today for its own machines (`lab/up.star`); the module makes it general, and the lab then uses the module.

## 2. The file

```yaml
project: shop            # made if it is not there
pool: { name: fast, driver: zfs, size: 200GiB }       # made only if driver is given
network: { name: shopbr0, subnet: 10.20.0.0/24 }      # made only if subnet is given

defaults:
  image: ubuntu:24.04
  cpus: 2
  memory: 2GiB
  disk: 20GiB
  user: deploy
  become: sudo
  packages: [curl]

nodes:
  - name: web-01
    address: 10.20.0.11
    groups: [web]
  - name: db-01
    image: images:rockylinux/9/cloud
    address: 10.20.0.21
    cpus: 4
    memory: 8GiB
    groups: [db]
    vars: { role: primary }
    disks:
      - { name: data, size: 100GiB, mount: /var/lib/pgsql, filesystem: xfs }
```

| Field of a node | Meaning | Default |
| --- | --- | --- |
| `name` | Name in LXD, host name and name in the fleet | required |
| `image` | Image with cloud-init, named as in LXD; from `images:` it is a `/cloud` variant | required, here or in `defaults` |
| `cpus`, `memory`, `disk` | Limits, and the size of the root disk | 1, `1GiB`, `10GiB` |
| `address` | Fixed IPv4 address in the network | leased by LXD's DHCP, then read back |
| `disks` | More volumes: `name`, `size`, and optionally `mount` and `filesystem` (`ext4` or `xfs`) | none |
| `networks` | More interfaces: `name` of an LXD network, `address` | none |
| `user`, `become`, `keys` | Account made for sidera, how it becomes root, and its public keys | `deploy`, `sudo`, the parameter `key` |
| `groups`, `vars` | As in the fleet | none |
| `packages`, `timezone`, `cloud_init` | Passed to cloud-init; `cloud_init` is merged last | none |
| `autostart`, `secureboot` | As in LXD | `true`, `false` |

`defaults` takes every field but `name` and `address`. Lists of a node replace those of `defaults`; `vars` are merged. A field the module does not know is an error that names the node, and the whole file is checked before anything is made: names and addresses used twice, an address outside the subnet, a size that is not one, a mount point used twice.

## 3. Use

```
sidera course apply main.star -p nodes=nodes.yaml -p key=~/.ssh/id_ed25519.pub -p fleet=fleet/shop.star
```

```python
load("@git//github.com/dihedron/sidera-module-library:lxd-nodes/nodes.star@v0.11.0", "connect", "nodes", "read")

def main(ctx):
    spec = read(local.read(src = "nodes.yaml").out.content)
    hosts = nodes(connect(spec), spec, key = KEY)   # host values, usable at once
    parallel(hosts, setup)              # setup is the course's own
```

- `read()` takes the text of the file: a module from Git cannot read a project's files. `connect()` opens the project of the file, which need not be there yet.
- `nodes()` returns one host value per node, in the order of the file. The course in `main.star` also writes the fleet file, with addresses, users, groups, variables and host keys, and returns the same as data.
- **Access:** the module installs the operator's *public* key and writes no private one. A course has no randomness, so it cannot make a key pair; it should not either, as it would then have to store it. `ssh-keygen` makes one, and the manual shows it.
- **Host keys** are read through LXD's agent, so the first SSH connection already knows which machine it talks to.
- `parallel` (default 2) is how many machines are made at a time. A busy disk makes LXD give up on an image after five minutes, as the lab showed.

## 4. Second runs and changes

- A second run changes nothing.
- A new node is made, and the others stay as they are.
- `cpus`, `memory`, a larger `disk`, new `disks` and `networks` are applied. What needs a restart is reported, and done only with `restart = true`.
- A change of `image`, of cloud-init fields, of the size of one of `disks`, a smaller disk, or a disk or a network taken away is refused, naming the node: it means a new machine.
- **A node that left the file is never deleted.** The run names it. `down.star` deletes the nodes given by name in `-p delete=`, only machines this module made (they carry its owner mark), and volumes only with `-p volumes=true`.

## 5. Threat model

| Threat | Mitigation |
| --- | --- |
| The file comes from someone else and reaches the LXD host | Only the fields above exist. No raw LXD configuration, no privileged option, no path of the LXD host. Whoever writes `cloud_init` is root in the machine, not on the host |
| A value breaks out of the cloud-init text or of the fleet file | Both are encoded (`yaml.encode`, `json.encode`), never pasted; names follow LXD's rules |
| Another machine takes a node's address and is configured in its place | Host keys come from LXD's agent, and SSH accepts only those |
| A machine of someone else has the same name | The owner mark is checked: it is refused, not adopted |
| Secrets in `vars` or `cloud_init` end up in the fleet file or in LXD's configuration | The manual says to use secret references; the fleet file is `0600` |

## 6. Limits

Virtual machines of Linux images with cloud-init and LXD's agent. No BSD (no agent), no containers, no IPv6 addresses, one LXD server or cluster per file. An LVM group that a machine makes on a whole disk may be activated by the LVM of the LXD host, on `zfs` and `lvm` pools; LXD then cannot restart the machine. The manual says how to filter those devices.

## 7. Tests

- Mocks: the example above, each error of the file, `defaults`, a second run, a changed node, a node that left, a machine of someone else.
- Lab: five machines (Ubuntu, Debian, Rocky, AlmaLinux, Alpine) with a data disk each; a course uses the hosts in the same run; the fleet file works in the next one; the second run changes nothing; one node added; `down.star`.
- Then `lab/up.star` is replaced by the module, and the library's lab run proves it.

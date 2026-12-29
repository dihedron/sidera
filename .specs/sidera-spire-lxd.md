# SPIRE on virtual machines of LXD, with node attestation through LXD

- **Status:** Proposed, 2026-12-29. Requested on the same day. Nothing is built before it is approved
- **Repositories:** `sidera-module-library` (two modules, and two parameters more in `lxd-nodes`). `lxd-spiffe` has the SPIRE plugins and stays as it is; the engine and the plugin `lxd` need no change that is known today
- **Related specs:** `sidera-lifecycle.md`, `sidera-lxd-nodes.md`, `sidera-lxd-plugin.md`; in `lxd-spiffe`, `.specs/lxd-spire-plugins.md` and the *Setup Guide*
- **Not in it:** courses and `sidera serve` that identify themselves with SPIFFE (B-3, B-26)

## 1. Goal

Given the address of an LXD API and a credential for it, one command makes virtual machines with Ubuntu 24.04 or 26.04, installs a SPIRE Server on one and SPIRE Agents on the others, and sets up the plugins `lxd_iid` of `lxd-spiffe`, so that each agent proves through LXD which machine it runs in. No join token and no secret is put into a machine by hand. The same modules install SPIRE on machines that are there already.

```
sidera course apply -p url=https://10.0.0.5:8443 -p nodes=nodes.yaml -p trust_domain=example.org spire-lxd/install.star
```

## 2. The modules

The library has one product to a module, so there are two, as with `patroni` and `patroni-lxd`:

| Module | What it knows |
| --- | --- |
| `spire` | SPIRE: the archive of a release, checked against a hash in the module; users, directories, units of systemd, configuration, trust bundle, registration entries, status, upgrade, removal. The node attestor is an argument, so that `openstack-spiffe` can use the module later |
| `spire-lxd` | LXD: the machines (through `lxd-nodes`), the identity of SPIRE in LXD with its group and grants, and the packages of `lxd-spiffe`. It has the five courses of `sidera-lifecycle.md` and `status.star` |

| Course of `spire-lxd` | What it does |
| --- | --- |
| `setup.star` | The SSH key, the project, the network and the machines, with `lxd-nodes` |
| `install.star` | `setup`, then the server, the identity in LXD, the grants, the agents, and the check that each agent has attested |
| `status.star` | The health of the server and of each agent, with the SPIFFE ID and the selectors of each. Changes nothing |
| `upgrade.star` | The server first, then one agent after another. SPIRE allows agents one minor version older than the server, never newer; the course refuses to skip a minor version |
| `uninstall.star` | The services, the packages, the grants and the identity in LXD. The data of the server, with its CA, only with `-p data=true -p confirm=TRUST_DOMAIN` |
| `teardown.star` | The machines |

`install -p hosts=GROUP` uses machines of the fleet that LXD has already; the name of each host must be that of its instance.

`lxd-nodes` gets the parameters `url` and `tls` (a directory with `client.crt`, `client.key` and `server.crt`) in all its courses: today its functions take a remote LXD, and its courses do not.

## 3. Two identities in LXD

| Who | What it may do | How it comes about |
| --- | --- | --- |
| sidera | Make the project and the machines, and an identity, a group and its grants | A client certificate that an administrator of LXD trusts once, before the first run (§4) |
| SPIRE Server | `can_view` and `can_view_instances` on the one project, and `can_access_files` on each machine with an agent | Made by the course. The key is made **on the SPIRE Server's machine** and never leaves it; the course reads the certificate and gives it to LXD as an identity of the type `tls` in the group `spire-TRUST_DOMAIN` |

SPIRE never gets the credential of sidera. With `-p identity=false` the course makes neither identity nor grants, for organisations where somebody else does: it prints the commands and checks that they have been done.

A group of LXD holds 99 permissions at most, so the course spreads the machines over groups of 90.

The machines attest with `file_pull`, the default of `lxd-spiffe`, which needs the narrower grant.

## 4. What must be there

- LXD 5.21 LTS or newer, whose API listens on an address that the machine of the SPIRE Server reaches. An LXD that listens on `127.0.0.1` only is not enough: the course checks this **from that machine** before it installs anything, and says what to set.
- The certificate of sidera, trusted by LXD. The manual has the commands, in the order in which they are typed.
- LXD's own certificate, which comes from the server and not over the network. SPIRE gets its fingerprint, and accepts no other.

## 5. How it is installed

1. **Server.** The archive `spire-VERSION-linux-ARCH-musl.tar.gz`; a user `spire`; `/etc/spire/server`, `/var/lib/spire/server`; SQLite and keys on disk; `agent_ttl` of one hour. The unit runs as `spire`, with the restrictions of systemd that it bears.
2. **Plugins.** The packages `lxd-server-plugin` and `lxd-agent-plugin`, checked against hashes in the module. `plugin_checksum` is computed from the binary on the host after that check.
3. **Trust bundle.** Read on the server with `spire-server bundle show` over SSH, and written to each agent. `insecure_bootstrap` is never used.
4. **Agents.** Run as root, which the plugin needs; after `lxd-agent.service`; `claim.project` set. The socket for workloads is `/run/spire/agent/public/api.sock`.
5. **Entries.** One node entry for all agents of the project (`lxd_iid:server:…`, `lxd_iid:project:…`), and those of workloads from a list in the parameter `entries`. An entry that is not in the list is left alone.
6. **Check.** The run ends well only when `spire-server agent list` has every machine, by its `volatile.uuid` as LXD tells it.

Versions: SPIRE 1.16.1 and `lxd-spiffe` 0.4.3 by default. `lxd-spiffe` is tested with SPIRE 1.15.5 and 1.16.0. 1.17.0 is out, and becomes the default once the end-to-end tests of `lxd-spiffe` have passed with it.

One server only. Several servers need a shared PostgreSQL, which the library can make (`patroni`); that is a later step. A CA above SPIRE's own (`UpstreamAuthority`) is an argument of the module, and empty by default.

## 6. Threat model

| Threat | Mitigation | What remains |
| --- | --- | --- |
| The credential of sidera leaks | Kept in `secrets/`, which Git ignores, with mode `0600`, or in Vault or SOPS. The manual says to end the trust after the installation if no more machines are to come | While it is trusted it administers LXD, which is root on the host of LXD |
| The SPIRE Server's machine is taken over | Its identity in LXD reaches the machines with an agent in one project, and nothing else | Whoever holds it can read and write **every file of those machines**, through `can_access_files`, and issue any identity of the trust domain. That machine is to be guarded like a CA. Put nothing else in the project |
| A machine claims to be another | The server reads the proof through LXD's API from the machine that it looked up, and names it by `volatile.uuid` | Root in a machine is that machine |
| Somebody makes a machine in the project and gets an identity | Without a grant on that machine the attestation fails (`lxd_forbidden`) | Whoever may edit machines can change some selectors, such as `profile` or `user.*`; the node entry uses `server` and `project` only |
| A copy of a machine has the key of the agent | An `agent_ttl` of one hour. The manual tells how to copy a machine | The copy passes for the original until the certificate ends |
| A false download | Hashes in the module, over HTTPS; SPIRE checks the hash of each plugin when it starts it | A release that is bad itself |
| A false SPIRE Server | The bundle comes over SSH, whose host keys were read through LXD | |
| The network between SPIRE and LXD is not trusted | TLS, and one fingerprint | LXD's new certificate stops attestation until the course has run again |
| The private key of SPIRE Server's CA is on disk | Directory of the user `spire`, mode `0700`; `uninstall` leaves it, and `data=true` deletes it | A KMS is a later step |

## 7. Tests

- `_test.star` with mocks: the hashes, the configuration of both sides, the grants and their split over groups, `identity=false`, a second run that changes nothing, the refusals.
- **Lab:** a server on Ubuntu 26.04, and agents on 24.04 and 26.04, on the LXD of this machine, in a project of their own. The checks: every agent attests; a workload gets its certificate; a second run changes nothing; restarts of the server, of an agent and of a machine; an upgrade from 1.15.5 to 1.16.1; `uninstall` and `teardown` leave nothing.
- **Refusals in the lab:** a machine without its grant, one in another project, and an agent that claims the name of another.
- LXD here is 5.21, and listens on `127.0.0.1:8443`. The lab needs it to listen on the address of the lab's bridge too.

## 8. To decide

1. **Two modules**, `spire` and `spire-lxd`, instead of one. Proposed: two, as OpenStack comes next.
2. **Who makes SPIRE's identity in LXD.** Proposed: the course, which needs the rights of an administrator; `identity=false` for the others.
3. **Containers.** Proposed: virtual machines only, as asked for. `lxd-spiffe` supports containers, and `lxd-nodes` does not make any.
4. **One SPIRE Server** for now. Proposed: yes.

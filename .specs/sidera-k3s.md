# A k3s cluster in the module library

- **Status:** Approved, 2026-12-31; built, 2027-01-01. Backlog B-23
- **Repository:** `sidera-module-library`, a new module `k3s`. The engine does not change
- **Related specs:** `sidera-lifecycle.md`, `sidera-module-platforms.md`, `sidera-identity.md`

## 1. Goal

k3s is Kubernetes in one program: a single file that brings its container runtime, its network and, on several servers, its own etcd. A course makes a cluster of it on hosts of the fleet, upgrades it node by node, and removes it, as the library does for etcd, Kafka and PostgreSQL.

```
sidera course apply -f fleet.star -p version=1.37.4 k3s/install.star
sidera course apply -f fleet.star k3s/status.star
sidera course apply -f fleet.star -p version=1.38.1 k3s/upgrade.star
```

It is also a trial of the language: one node has to exist before the others can join, and what they join with is a secret.

## 2. The cluster

| Servers | Datastore | Meant for |
| --- | --- | --- |
| 1 | SQLite, k3s's default | Trials, and places where a restart may interrupt |
| 3 or 5 | etcd, built into k3s | Everything else |

- An even number of servers is refused: it survives no more failures than one server less.
- Agents are any number, also none. Workloads run on servers too, unless `taint=true` keeps them off.
- A cluster of one server that gets two more changes from SQLite to etcd. k3s does that itself when it starts with `cluster-init`; the course says so first, and wants `-p backup_taken=true`.
- An external database (PostgreSQL, MySQL) as the datastore is left out: etcd needs no second cluster beside it.

The host names in the fleet are the names of the nodes. Two hosts with one name are refused.

## 3. The courses

| Course | What it does |
| --- | --- |
| `install.star` | Makes the cluster, brings it to its settings, or adds hosts that are new in the group |
| `status.star` | The nodes, their versions and whether they are ready; the members of etcd; the last snapshot and when the certificates end. Changes nothing |
| `stop.star -p node=NAME` | Moves the workloads away (`drain`), stops k3s and all its containers on the node, and keeps it off at a restart |
| `rejoin.star -p node=NAME` | Brings it back and lets workloads in again |
| `upgrade.star -p version=...` | One node after another, the servers first |
| `remove.star -p node=NAME` | Takes a node out for good: drained, deleted from the cluster and from etcd, and uninstalled |
| `uninstall.star` | Stops and removes k3s on all hosts. The data stay, unless `-p data=true -p confirm=NAME` |

There is no `setup.star`: `lxd-nodes` and `openstack-nodes` make machines, and any host will do.

As everywhere in the library, `stop`, `upgrade` and `remove` refuse, with nothing changed, when etcd would lose its majority, or when a node that should be ready is not.

### 3.1 The order of an installation

1. Everything that can be wrong is looked at on all hosts at once: system, processor, memory, clock, names, free ports, SELinux, and an earlier k3s that the module did not make.
2. The program goes to all hosts at once.
3. The first server starts, alone, and is waited for.
4. The other servers join one at a time, as each changes the majority of etcd. When all of them were in the cluster and none runs, as after `uninstall.star`, they start together: etcd waits for its majority, so one alone never gets ready.
5. The agents join together, in groups of 20: k3s recommends no more than 50.
6. All nodes are waited for until they are `Ready`.

A second run changes nothing. A changed setting restarts k3s on one node after another; the containers go on meanwhile.

### 3.2 How the program gets there

k3s is usually installed with a script from the web that runs as root. The module does not use it. It downloads the one file of the release, compares it with the SHA-256 that the module holds for each version it knows, writes the configuration and the service itself, and so knows what to remove. A version that the module does not know is taken with its hash as a parameter, as in `etcd`.

With `airgap=true` the images of k3s's own parts (195 MB) go to the hosts too, through the controller, so that a node needs no way to the internet. Images of workloads are not the module's business.

### 3.3 Upgrades

- One minor version at a time, as Kubernetes asks; the course refuses more, and an older version.
- Before the first node a snapshot of etcd is taken. SQLite is copied while k3s is stopped.
- Servers first, one at a time, then the agents, one at a time or `-p at_once=N`.
- `drain=true` moves the workloads away before each node. Without it they go on, since containers outlive a restart of k3s, but workloads that talk to the API see a short gap.
- It stops at the first node that does not come back, and the next run goes on from there.

## 4. Secrets

| Secret | Who makes it | Where it is |
| --- | --- | --- |
| Server token | `local.password` on the controller, or a reference such as `vault:...` | On servers only, in a file of root's |
| Agent token | The same, another one | On servers and agents, in a file of root's |
| Private keys of the cluster | Each server, as k3s does | They never come to the controller |
| `kubeconfig` of the administrator | k3s | On servers, readable by root. It is fetched on request only |

- **Two tokens.** Whoever has the server token is administrator of the cluster, and k3s gives agents the same one unless told otherwise. The module always sets an agent token of its own.
- **A node checks the cluster before it says its token.** k3s takes a token in a long form too, which has the hash of the cluster's CA. The course reads the CA of the first server over SSH, which is trusted already, and gives the others the long form. So nobody between two nodes can pass for the cluster. The first server alone starts with the short form, as there is no CA before it.
- **The tokens are never arguments** of a command or part of a service's definition, where all users of a host could read them.
- **`kubeconfig`** is full access without an end. `install` does not fetch it. `-p kubeconfig=secrets/k3s.yaml` does, mode `0600`, with the address of the cluster in it; the manual says how to make one with less rights.
- The secrets of Kubernetes are encrypted in the datastore (`secrets-encryption`), from the start: turning it on later is a procedure of its own.
- **The tokens cannot change** on a cluster that is there. k3s 1.37 takes another agent token, and refuses to start the next time; the lab showed it. The course compares the tokens of all nodes with its own before it changes anything.
- The server token also opens the snapshots. Without it, no snapshot can be restored: the manual says to keep both, and apart.

## 5. The hosts

| System | |
| --- | --- |
| Ubuntu 24.04 and 26.04, Debian 13 | Yes |
| AlmaLinux and Rocky Linux 9 and 10 | Yes. With SELinux enforcing, which stays on, the policy `k3s-selinux` comes from Rancher's repository, whose key the module holds. On 10, `kernel-modules-extra` too. The policy for 9 loads on 10 too, without a denial in the audit log |
| Alpine | Yes, with OpenRC and its cgroups |
| BSDs | No: containers need Linux |

amd64 and arm64. A server needs 2 GB of memory and an agent 512 MB; less is refused, unless `small=true`.

**The firewall is not changed.** The course tries the TCP ports of the first server from every other node before it starts anything there, and a closed port is an error that names both hosts and the port. UDP gives no answer to try, so at the end of every run each node pings the others through the network of the pods. That needs no pod and no image. The manual has the list for the module `firewall`:

| Port | From, to |
| --- | --- |
| 6443/tcp | All nodes and administrators, to servers |
| 2379 and 2380/tcp | Servers, to servers |
| 10250/tcp | All nodes, to all nodes |
| 8472/udp | All nodes, to all nodes; never the internet |

VXLAN (8472) carries the traffic between pods in plain text. `encrypt=true` uses WireGuard in its place (51820/udp).

**How others reach the API.** An agent knows all servers and changes by itself when one is gone. People and pipelines need one address that survives a server: `address=` names it, a load balancer or a name in DNS that is there already, and it goes into the certificate. The module makes no load balancer.

## 6. Settings

| Setting | Default | |
| --- | --- | --- |
| `servers`, `agents` | `group:k3s-server`, `group:k3s-agent` | The hosts |
| `version` | The newest that the module knows | |
| `address` | None | The common address of the API |
| `disable` | None | Parts of k3s to leave out: `traefik`, `servicelb`, `local-storage`, `metrics-server` |
| `encrypt` | `false` | WireGuard between the nodes |
| `taint` | `false` | No workloads on servers |
| `pods`, `services` | `10.42.0.0/16`, `10.43.0.0/16` | Networks. They cannot change later: the course refuses |
| `snapshots`, `keep` | Every 12 hours, 5 kept | k3s's default. On the server itself, so not a backup: copying them elsewhere is a voyage of its own |
| `hashes` | None | For a release that the module does not know |
| `config` | `{}` | Any other setting of k3s, as a JSON object. One that the module sets itself is refused |
| `airgap`, `small` | `false` | As above |

Settings that all servers must share are written to all of them from one place, so they cannot differ.

## 7. Threat model

| Threat | Mitigation | What remains |
| --- | --- | --- |
| The download was changed on its way or at its source | The SHA-256 of each release is in the module; no script from the web runs | A release that was bad when the hash was taken |
| Somebody between two nodes passes for the cluster | The long form of the token, with the hash of the CA that was read over SSH | Who controls the first server |
| An agent is taken over | It has the agent token only: it can add nodes, not administer | It has the secrets of the pods that ran on it, as in any Kubernetes |
| A taken-over agent adds nodes of its own | `status` lists nodes that are not in the fleet, and the manual says what to do | Until somebody looks. The token of the agents cannot change: k3s would then not start again on any server, so the course refuses it |
| A token shows in a log or in the list of processes | Secrets of sidera, masked; in a file of root's on the host | Root on the host |
| `kubeconfig` is copied from the controller | Not fetched unless asked for | It has no end: whoever fetched it has to guard it |
| A snapshot is copied | Encrypted secrets, and the token is needed to restore | The rest of the objects is readable |
| Pods talk to all others and to the hosts | Not solved: Kubernetes allows it unless a policy forbids it. The manual says so | Policies are for whoever runs the workloads |
| Traffic between nodes is read | `encrypt=true` | Off by default, as the network inside a data centre is often trusted, and WireGuard costs speed |
| A wrong run stops the cluster | One server at a time; refused without a majority; a snapshot before an upgrade | One server alone stops while it restarts |
| `uninstall` deletes data by mistake | The name of the cluster in `confirm` | |

## 8. Tests

- **`course test`** against mocked operations: the order of the nodes, one server and three, two refused, a second run, a new agent, a changed setting, tokens in no argument, refusals before any change, an upgrade that goes on after a failure.
- **For real,** on virtual machines: three servers and two agents, of Ubuntu 26.04, Debian 13, Rocky Linux 10, AlmaLinux 9 and Alpine in one cluster. A workload with three copies and a service answers all the time, while one server is cut off, stopped, brought back and upgraded.
- Each system once as the only server.
- One server that becomes three, with its objects kept.
- A wrong CA in the token: the node does not join.
- A snapshot of the lab, restored by the steps of the manual.
- SELinux enforcing, with no denial in the audit log.
- `airgap`, on machines without a way out.

It fits this machine: 10 GB of memory for the five.

## 9. Left out

- **What runs in the cluster.** Manifests, Helm charts and `kubectl apply` are a plugin of their own, if wanted: Kubernetes has an API, and shell scripts around `kubectl` would be a poor way to it.
- **Restoring a snapshot by a course.** It throws away what came after, on all servers. The manual has the steps, tried in the lab; a course can follow.
- Hardening after the CIS benchmark for Kubernetes, beyond encrypted secrets and file modes: a `k3s-cis` of its own, as for the systems.
- An external datastore, other networks than k3s's own, IPv6, GPUs, a private registry.
- A load balancer for the API, and VRRP.

## 10. Decided, 2026-12-31

1. **The program without k3s's own script** (3.2): its hash is checked, and the module knows what it made. The price: the module has to follow when k3s changes its service.
2. **etcd on three or five servers, SQLite on one, nothing else** (2).
3. **The firewall is checked, not changed** (5), and the ports are in the manual.
4. **`kubeconfig` stays on the servers** unless somebody asks for it (4).
5. **No operations for what runs in the cluster** (9). Deploying to Kubernetes would be a plugin with a spec of its own.

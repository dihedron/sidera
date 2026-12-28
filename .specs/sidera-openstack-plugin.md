# The `openstack` plugin

Status: **approved** (2026-12-28), steps 0 to 5 built; section 12 says what came out differently, and the sections above it are as built. Backlog B-54. After the plugin `lxd` ([sidera-lxd-plugin.md](sidera-lxd-plugin.md)), whose shape it keeps; section 9 says what the plugins for other clouds (B-55 to B-59) can take from it.

## 1. Purpose

A first-party plugin that manages what a project has in an OpenStack cloud: networks, subnets, routers, security groups, floating IPs, key pairs, volumes and servers. With it a course can build machines and then configure them over SSH in the same run, and a fleet can be the servers of a project. It works on any OpenStack, OVHcloud's Public Cloud included, which is one.

Not in the first version: the administration of the cloud (projects, users, roles, quotas, flavors, hypervisors), object storage, Heat, Magnum, Octavia, Designate, images as objects, snapshots and backups, and resizing a server. The generic operation of section 4.3 reaches some of them.

## 2. Decisions

| Decision | Choice | Why |
| --- | --- | --- |
| Client | `github.com/gophercloud/gophercloud/v2`, Apache-2.0 | The Go client that Terraform's provider uses. It has every service named here, tags and the revision numbers of Neutron |
| License, repository | AGPL-3.0-only, as sidera, whose SDK it links; `dihedron/sidera-openstack-plugin`, binary `sidera-openstack` | As the other plugins |
| Sign-in | An application credential, or a user and password | An application credential belongs to one project, can expire, can be limited to some calls, and is revoked alone. The manual shows only this one first |
| Where the sign-in comes from | The arguments of `openstack.connect` only. No `clouds.yaml` and no `OS_*` variables | Explicit over implicit (AGENTS.md); a plugin starts with an empty environment anyway |
| Shape of operations | One idempotent operation for each kind of object, with `state`, as in `lxd` | As the core operations |
| Two objects of one name | An error, `ambiguous`, which lists their IDs | OpenStack allows it. To take the first one would change the wrong server one day |
| Ownership | An endpoint may name an `owner`; the plugin marks what it creates, and refuses to change or delete what lacks the mark | As `lxd`, but here the project is often shared with other tools |
| A creation whose answer is lost | Never sent again blindly: the plugin first looks for an object with the key of the call | A second `POST` makes a second server, which costs money |
| What cannot change in place | `precondition`, which names the argument | A course that replaces a server deletes the old one first, in sight |

## 3. The endpoint

```python
os = openstack.connect(
    auth_url = "https://keystone.example.org:5000/v3",
    credential_id = "3f1c...", credential_secret = secret("vault:kv/openstack#secret"),
    region = "RegionOne", owner = "sidera-web",
)
```

| Argument | Meaning |
| --- | --- |
| `auth_url` | Keystone, version 3 |
| `credential_id`, `credential_secret` | An application credential. The secret is a secret |
| `user`, `password`, `user_domain`, `project`, `project_domain` | The other way to sign in. One of the two is required, and both together are refused |
| `region`, `interface` | The region, required when the catalog has more than one; `public` (default) or `internal` |
| `ca_cert` | The CA of the cloud, if it is not a public one. There is no way to turn the check of certificates off |
| `owner` | The mark of what the course owns (section 5) |
| `timeout` | Of one request. Waiting for a server has the deadline of the operation |

`connect` itself makes no request (core spec §6). At the first operation the plugin signs in, and reads the catalog and the project's ID. A service that the catalog lacks is an error when an operation needs it. The token stays in the memory of the plugin, is renewed when it expires, and is revoked at the end of the run. An address without TLS, in `auth_url` or in the catalog, is refused unless it is loopback: the token would travel in clear.

## 4. Operations

Each takes the endpoint first, and `state = "present" | "absent"`. Check mode gives the difference as a diff. A reference to another object (`network`, `image`, `flavor`) is a name or an ID; a name that two objects have is `ambiguous`.

### 4.1 Objects

| Operation | Arguments besides `name`, `description` | Only at creation |
| --- | --- | --- |
| `openstack.network` | `mtu`, `port_security`; `external` and `shared` need rights that a project seldom has | |
| `openstack.subnet` | `network`, `cidr`, `gateway`, `dns`, `dhcp`, `pools`, `routes` | `network`, `cidr` |
| `openstack.router` | `external_network`, `subnets`, `routes` | |
| `openstack.security_group` | `rules`: a list of `{direction, protocol, ports, remote}`, where `remote` is a CIDR or a group. The list is complete: other rules are removed. Neutron gives a new group two rules that let everything out; they stay unless the list has a rule with `direction = "egress"` | |
| `openstack.port` | `network`, `addresses`, `security_groups`, `allowed_addresses` (for a virtual IP) | `network` |
| `openstack.floating_ip` | `network`, `port` or `server`. Its name is its description, as it has no name | `network` |
| `openstack.key_pair` | `public_key` | all: another key of the same name is `precondition` |
| `openstack.volume` | `size` (it can grow), `type`, `image`, `zone` | `type`, `image`, `zone` |
| `openstack.server_group` | `policy` | `policy` |
| `openstack.server` | below | |

```python
web = openstack.server(os, name = "web-1", image = "debian-13", flavor = "m1.small",
    networks = ["web"], security_groups = ["ssh", "web"], key_pair = "ops",
    volumes = ["web-1-data"], user_data = local.read(src = "cloud-init.yaml").out.content,
    metadata = {"role": "web"}, state = "running", wait = "ssh_keys")
```

`state` is `running`, `stopped` or `absent`. `image`, `flavor`, `networks`, `key_pair`, `user_data`, `root_volume`, `zone` and `server_group` count at creation; later `image`, `flavor`, `networks` and `ports` are compared, and a difference is `precondition`. `security_groups`, `volumes` and `metadata` can change. `networks` takes the networks to get a new port on, and `ports` those made before. `root_volume = {"size": 20, "type": "ssd", "keep": False}` boots from a volume.

`wait` says when the operation ends: `active` (default), or `ssh_keys`, once the host keys are known (section 4.4). A server that goes to `ERROR` fails the operation at once with the fault that Nova gives, and stays there to be looked at. The result has `id`, `address` (the first floating IP, else the first fixed one), `addresses` by network, and `host_keys`.

`absent` deletes the server and waits until it is gone. Volumes given in `volumes` stay, and so does a floating IP.

`user_data` is not a secret, and a secret there is refused: every process of the server can read it from the metadata service, at any time. The manual shows the way that works: the course writes secrets over SSH later.

### 4.2 Reading

| Operation | What |
| --- | --- |
| `openstack.info(os, kind, name)` | An object as the API returns it |
| `openstack.list(os, kind, filter)` | The objects of a kind, all pages, up to a limit that is an error when it is reached |
| `openstack.console(os, server, lines)` | The end of the console's log, to see why a server does not start |

### 4.3 The rest of the API

`openstack.object(os, service, path, name, key, body, create_body, update, state)` manages a collection that follows the common pattern of OpenStack (`GET` with `?name=`, `POST`, `PUT` or `PATCH` as `update` says, and `DELETE`; `key` is the word that the API puts around an object), and compares only the fields of `body`. `openstack.query(os, service, path)` is a `GET`. They cover DNS zones, load balancers and the like until these have an operation, without a schema.

### 4.4 Host keys

A new server has host keys that nobody knows yet, and sidera checks them strictly. With the usual images, cloud-init prints the public keys on the console at the first start, between two marker lines. `wait = "ssh_keys"` reads them there, through Nova's API and so over TLS, and keeps the Ed25519 and ECDSA keys in the metadata of the server (an RSA key is longer than the 255 characters that a value may have). They are read from the console once, for a server that the same call created, and from the metadata after that: later, whoever is root on the server can print anything there. An image that prints no keys fails after the deadline, and the message says what to do: give a host key through `user_data`, or leave `wait` out and supply the key.

### 4.5 Fleet source

With `fleet: [fleet.star, "plugin:openstack"]`, the servers of a project are hosts.

```yaml
sources:
  openstack:
    auth_url: https://keystone.example.org:5000/v3
    credential_id: 3f1c...
    credential_secret: env:OS_SECRET
    select: {role: web}      # only the servers with this metadata; default: all
    owner: sidera-web        # only those with this mark
    address: floating        # or fixed, with network: NAME
    user: debian
    become: sudo
```

| Field of the host | From |
| --- | --- |
| `name` | The name of the server. Two servers of one name fail the fleet, with their IDs |
| `address` | As `address` says. A server without one is listed as `unreachable`, with the reason |
| `user`, `port`, `become` | The metadata `sidera_user` and `sidera_port`, else the settings. `become` comes from the settings only |
| `groups` | The metadata `sidera_groups`, separated by commas |
| `vars` | The metadata `sidera_var_NAME`; and `openstack_id`, `openstack_zone`, `openstack_flavor` |
| `host_keys` | Those that section 4.4 kept. A server without them is checked against `known_hosts` |

The source only reads. To sign in as a user of the cloud, its settings are `os_user` and `os_password`: `user` is the login user of the hosts.

## 5. Marks

| Object | The mark |
| --- | --- |
| Server, volume | Metadata `sidera_owner` and `sidera_key`, sent with the creation |
| Network, subnet, router, port, security group, floating IP | A tag, `sidera:OWNER`. Neutron does not take it with the creation, so the object is made with the key of the call as its description; then come the tag and the real description |
| Key pair, server group | None is possible. A key pair is deleted only if its public key is the one given; a server group only if it has no members |

A creation that is interrupted between the two requests leaves an object with the key as its description. The same call, sent again or resumed, finds it and finishes it. Another run does not take it for its own: it fails with `precondition` and names the object, for a person to remove.

The key of a call is the one that plugins already get from sidera, and is the same when a run resumes.

A change to a Neutron object sends the revision that was read in `If-Match`, and a mismatch is `concurrent_modification`. Nova and Cinder have no such check: the plugin reads the object just before the change, and the gap stays.

## 6. Errors and waiting

| Kind | When |
| --- | --- |
| `ambiguous`, `not_found` | A name that two objects have, or none |
| `quota` | The quota of the project, with the resource that is short |
| `forbidden` | The credential may not do this |
| `precondition` | An argument that counts only at creation; an object without the mark; an object in use |
| `openstack` | Anything else, with the request ID, which the cloud's administrators need |

A `GET` that fails with 429, 502, 503 or 504 is tried again with growing pauses, `Retry-After` respected, within the deadline. Of the others only 429 is, which says that nothing was done; after a `POST` whose fate is unknown the plugin looks for its key, as above. Waiting asks every 2 seconds, then less often up to 10.

A cancelled run stops waiting. The server that is being made goes on in the cloud; it has the mark and the key, and the next run finds it.

## 7. Threat model

| Threat | Mitigation | What remains |
| --- | --- | --- |
| The credential leaks | It is a secret: redacted, in memory only, never in events. The manual asks for an application credential with an expiry, not `unrestricted`, with access rules | Whoever has it can do all that it allows until it is revoked. A password opens more than one project: the manual advises against it |
| The token leaks | Memory only; revoked at the end; TLS required, also for the addresses of the catalog; redirects to another host are not followed | A run that is killed leaves a token until it expires |
| Somebody answers in the place of the cloud | The certificate is always checked, with `ca_cert` for a private CA | |
| A course deletes what others own | `owner`; an ambiguous name is an error; no operation acts on many objects | Without `owner`, everything of the project. Marks can be changed by anyone with access to the project: they guard against mistakes, not against attacks |
| False host keys | They come from the API, for a server this call has just made, and never from the network; then from the metadata, which the server cannot change | Whoever can change the metadata of the project, or an image that prints false keys |
| Metadata sends a course to another address or user | `sidera fleet show` shows it; `become` is not taken from metadata; host keys are checked; `owner` and `select` limit the servers | Whoever can write metadata can add a server of theirs to a group, and receive what the course sends to that group. The manual says so beside the setting |
| Secrets in `user_data` | Refused | A secret that is written as plain text in the course |
| A creation is sent twice, and costs twice | The key of the call | |
| Huge or odd answers | Limits on the size of answers, of the console's log and on the number of pages; fuzz targets for what the plugin parses itself | |
| A security group opens more than was meant | `remote` is required in every rule that lets traffic in: the whole internet is written `0.0.0.0/0` | |

## 8. Tests

- **Unit**, against a fake of the APIs with `httptest`: every operation twice, through the harness of `pkg/sdk/sdktest`; two objects of one name; a creation whose answer is lost, and one cut between its two requests; quota, 409, 429; a catalog with an address without TLS; a server that ends in `ERROR`.
- **Fuzz**: the host keys in the console's log, metadata into a host, the rules of security groups.
- **Fleet source**: goldens, as for `lxd`.
- **Lab** (`make lab`): DevStack in one virtual machine, with Keystone, Nova, Neutron, Glance and Cinder, made by the modules `lxd-nodes` and `devstack` of the library. A course makes a network, a router, a security group and a server, logs in over SSH with the key read from the console, and takes everything away; then nothing with the mark is left. Every operation runs twice. It needs 16 GiB of memory, so it does not run beside the soak or another large lab.
- **A real cloud**, once before 1.0.0, by hand and with the user's consent, as it costs money: OVHcloud's, which also proves that B-59 needs no servers of its own.

Coverage is 80% or more, as everywhere.

## 9. What the other clouds can take from it

This is the material for the plan of B-55 to B-59, not a design: a shared package is written when the second plugin needs it.

| Question | OpenStack | The others |
| --- | --- | --- |
| Marks | Metadata and tags, partly after the creation | AWS, GCP and Azure take tags or labels with the creation of most objects |
| A creation sent twice | The key as a mark, then a search | AWS has `ClientToken` and GCP `requestId`: the key of the call fits both. Azure creates by name with `PUT` |
| Names | Can repeat | Can repeat on AWS; unique on GCP and Azure, within a project or a resource group |
| Host keys | The console's log | The console's log on AWS too; to be studied for the others |
| Sign-in without a lasting key | Application credentials with an expiry | Federation with the identity of the workload: one design with B-3 |
| Tests | DevStack, free | No full emulator that can be trusted: a fake in the unit tests, and a paid account with a limit on what is spent |

## 10. Steps

Each is a pull request with its tests and its part of the manual.

| Step | Content | Done when |
| --- | --- | --- |
| 0 | The repository, from that of `sidera-lxd-plugin`: build, CI, scans, signing | CI is green; `sidera plugin install` takes the binary |
| 1 | `connect`, `info`, `list`, `query`, the errors, the fake | A wrong address, credential or certificate gives a clear error |
| 2 | Network, subnet, router, security group, port, floating IP, key pair; marks | Each passes the harness against the fake |
| 3 | Volume, server group, server, console, host keys | A server goes through every state twice against the fake |
| 4 | The fleet source, `object` | Goldens |
| 5 | The lab | The course of section 8 passes on DevStack |
| 6 | The manual, a module `openstack-nodes` in the library like `lxd-nodes`, version 0.1.0 | A signed release |

Steps 0 to 4 need no lab.

## 11. Decided with the approval

1. The operations of section 4.1 are the first version; load balancers, DNS and images come later, through `object` until then.
2. The sign-in comes from the course only, without `clouds.yaml`.
3. A server without published host keys fails with `wait = "ssh_keys"`, and its key is never taken on trust.
4. A public repository `dihedron/sidera-openstack-plugin`, and a signing key of its own as the other plugins have, which a person makes and keeps.

## 12. What came out differently

| Planned | Built | Why |
| --- | --- | --- |
| `networks` of a server takes names or `{"port": ...}` | Two lists, `networks` and `ports` | An argument has one type, and a list cannot hold both |
| `description` for every kind | Not for servers, server groups and key pairs | Nova has none in the version of its API that every cloud offers |
| The services are checked at the sign-in | When an operation needs one | A cloud without Cinder is good for a course that uses no volume |
| `image` is compared | By the name of the image that the server was made from; not for a server that starts from a volume | An image that is published again under its name does not make the servers wrong; Nova does not tell the image of a volume |
| `list` leaves the filter to the cloud | The plugin compares it | Nova ignores a filter that it does not know, and reads a name as a regular expression |
| `object` changes with `PUT` | `PUT` or `PATCH`, and `key` | Designate changes a zone with `PATCH`, and puts no word around an object |
| | `object` with an `owner` needs the mark in `create_body` | The plugin cannot know how a service that it does not know marks an object |
| | A floating IP that a run cut short left half made is removed by hand | Its name is its description, which holds the key of the call until it is finished |

The lab found two things that the fake did not show. Nova refuses even to list the server groups when one has a policy that starts with `soft`, unless the request asks for version 2.15 of its API. And it shows a deleted server as `DELETED` for a moment, or as `SOFT_DELETED` for days, which counts as gone.

## 13. Power, pause and shelving

Proposed on 2026-12-28, before version 0.1.0; not approved yet. It applies to `openstack.server`, to `lxd.instance` (version 0.8.0 of its plugin) and to the modules `openstack-nodes` and `lxd-nodes`.

A shutdown and a cut of the power are two states to ask for, and OpenStack gets two more:

| `state` | OpenStack | LXD | Data |
| --- | --- | --- | --- |
| `running` | `os-start`, `unpause` or `unshelve`, as the state there needs | start | |
| `stopped` | `os-stop`: Nova asks the system to shut down, and cuts the power after `shutdown_timeout`, 60 s by default | stop with a timeout of 60 s; an error if the system is not down by then | All is written, unless Nova's timeout ended |
| `off` | a hard reboot, then `os-stop` | stop with `force` | What was only in memory is lost, as intended |
| `paused` | `pause`: the server stays in the memory of its host, and does not run | not offered | Kept, while the host is up |
| `shelved` | `shelve`: a shutdown and an image of the root disk, and the server leaves its host | not offered | The disks are kept, the memory and any ephemeral or swap disk are not |

Rules:

1. A second run changes nothing. `stopped` and `off` are both satisfied by a server that is down, `paused` by `PAUSED`, and `shelved` by `SHELVED` and `SHELVED_OFFLOADED`.
2. The way out of `paused` and `shelved` is `running`. `stopped`, `off` and `shelved` on a paused server resume it first: Nova refuses to stop it, and shelving it as it is would skip the shutdown. `stopped` and `off` on a shelved server unshelve it first.
3. `paused` on a server that is down or shelved is `precondition`: to start a server only to pause it is not what anybody means.
4. The diff names each step. A server in any other state, such as `SUSPENDED` or `RESCUE`, is `precondition` as today.
5. `absent` works from every state, and cuts the power as today.

Nova has no call for users that cuts the power and leaves the server down: `os-stop` takes no option. Measured on DevStack with a small image:

| Step | Seconds |
| --- | --- |
| Hard reboot, until the next call is accepted; the power is cut at its start | 2.7 |
| `os-stop` after it: the system is booting, and does not hear the request to shut down | 34, and up to `shutdown_timeout` |
| Pause; shelve with a 21 MB image; unshelve | 0.5; 4; 15 |

So after `off` the services of an OpenStack server may run again for up to a minute before it is down. In a cluster, the member may join again in that time. The manual says so. The server keeps its addresses, its image and its volumes through shelving.

In the library:

- `power.star` of `openstack-nodes` takes `running`, `stopped`, `off`, `restarted`, `paused` and `shelved`, and that of `lxd-nodes` the first four. `restarted` is a shutdown and a start.
- `down.star` of `lxd-nodes` shuts a machine down before it deletes it, when its disks stay, as `openstack-nodes` does.
- The manual of `lxd-nodes` says that a stop cuts the power, while the plugin asks LXD for a shutdown. A test on a real machine, with a file written just before, settles which is true, and the manual follows.

Threats: none new. The mark is checked before every action, as for `stopped`. Shelving stores the root disk as an image of the project, which whoever reads the images of the project can read; the manual says so.

Tests: each pair of states against the fakes, twice; the fake of Nova refuses what Nova refuses (`os-stop` on a paused server or during a reboot, `os-start` on a shelved one). On the lab: a file written just before survives `stopped` and `shelved`, and one written without a sync does not have to survive `off`; the host key and the address are the same after `shelved`.

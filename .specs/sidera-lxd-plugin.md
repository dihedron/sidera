# The `lxd` plugin

Status: sketch, for review. Backlog B-17; [sidera-lab.md](sidera-lab.md) §5 says why it comes first.

## 1. Purpose

A first-party plugin that manages LXD through its REST API: projects, networks, storage pools and volumes, profiles, instances, snapshots, and commands and files inside instances. With it, a course can build and reset a lab, so that `test/lab/lab.sh` and the lab scripts of ligo and veho become courses.

Non-goals for the first version: clustering (members, groups, evacuation), images as objects of their own (publish, export, aliases), certificates and trust, network ACLs, forwards, peers and zones, storage buckets, metrics, migration between servers, and interactive consoles. The generic operation of §4.3 reaches most of them anyway.

## 2. Decisions

| Decision | Choice | Why |
| --- | --- | --- |
| Client | LXD's own Go client, `github.com/canonical/lxd/client` | It handles operations, `exec`, files, image copies and certificates. The module is under AGPL-3.0 (its `COPYING`, `client/` included) |
| License | The plugin is AGPL-3.0-only, as LXD; sidera was MIT up to 0.15.0 | A plugin is a process of its own, which sidera speaks to over gRPC (spec §9). The plugin links sidera's SDK, which was MIT and is AGPL-3.0-only from 0.16.0 on |
| Kind of operations | `api`, on an endpoint made by `lxd.connect` (spec §6) | LXD is reached from the controller, as any API |
| Transports | The Unix socket of the controller, and HTTPS with a client certificate, both from the first version | The socket is how the lab works today; HTTPS reaches a remote LXD |
| Shape | One idempotent operation per kind of object, with `state`, like `user.user`; actions (`exec`, `restore`) are not idempotent | As the core operations (spec §6) |
| Ownership | An endpoint may name a tag; then the plugin sets it on what it creates, and refuses to change or delete what lacks it | The lab's safety rule (`sidera-lab.md` §4), moved into the plugin |
| Concurrency | Every change sends the `ETag` of what it read in `If-Match`; a mismatch is `concurrent_modification` | Two courses, or a course and a person, cannot overwrite each other silently |
| Where the code lives | [dihedron/sidera-lxd-plugin](https://github.com/dihedron/sidera-lxd-plugin), a module of its own; the binary is `sidera-lxd`, installed with `sidera plugin install` | The license differs from sidera's. It depends on a tagged release of sidera's SDK, which proves the SDK from outside |
| Incus | Not targeted; no LXD-only feature is used where Incus differs, so that a later `incus` endpoint is cheap | Open question 2 |

## 3. The endpoint

```python
lx = lxd.connect(socket = "/var/snap/lxd/common/lxd/unix.socket", project = "sidera-lab", owner = "user.sidera-lab")

remote = lxd.connect(url = "https://lxd.example.org:8443",
                     client_cert = "certs/sidera.crt", client_key = secret("file:certs/sidera.key"),
                     server_cert = "certs/lxd.crt", project = "ci")
```

| Argument | Meaning |
| --- | --- |
| `socket` | Path of the Unix socket. Default: the snap's, then `/var/lib/lxd/unix.socket` |
| `url`, `client_cert`, `client_key`, `server_cert` | HTTPS. The server certificate is pinned: there is no trust on first use and no system CA. `client_key` is a secret |
| `token` | A bearer token of LXD 6 or later, a secret, in place of `client_cert` and `client_key` (approved on 2026-12-29). The plugin does not renew it. There is no OpenID Connect: it takes a person at a browser |
| `project` | The project of every operation, unless one overrides it. Default `default` |
| `owner` | A config key that marks what the course owns, such as `user.sidera-lab`. Set to `yes` on every object the plugin creates; an object without it is read, never changed or deleted |
| `timeout` | Of one request, and of one wait on an operation |

`Connect` checks the server (`GET /1.0`), its API extensions, and that the project exists.

## 4. Operations

### 4.1 Objects

Each takes the endpoint first, and `state = "present" | "absent"` (default `present`). `config` and `devices` are compared key by key: keys the course gives are set, others are left as they are unless `exact = True`. `Check` gives the difference as a diff, as file operations do.

| Operation | API | Arguments besides `name`, `description`, `config` |
| --- | --- | --- |
| `lxd.project` | `/1.0/projects` | `features` (only at creation; LXD refuses to change them on a used project) |
| `lxd.network` | `/1.0/networks` | `type` (`bridge`, `macvlan`, ...; only at creation) |
| `lxd.storage_pool` | `/1.0/storage-pools` | `driver`, `source` (only at creation) |
| `lxd.storage_volume` | `/1.0/storage-pools/{pool}/volumes/custom` | `pool`, `content_type` (`filesystem`, `block`), `size` |
| `lxd.profile` | `/1.0/profiles` | `devices` |
| `lxd.instance` | `/1.0/instances` | `type` (`container`, `virtual-machine`), `image` (alias or fingerprint, with `server` and `protocol`, for creation), `profiles`, `devices`, `state = "running" \| "stopped" \| "absent"`, `wait_agent` |

What can only be set at creation (an instance's type or image, a pool's driver) is never changed in place: a different value fails with `precondition`, naming the argument. A course that wants a new instance deletes the old one first, in sight.

`lxd.instance` with `state = "absent"` stops the instance first. From 0.8.0, `state = "off"` cuts the power, while `stopped` is a shutdown (`sidera-openstack-plugin.md` §13). `wait_agent = True` waits until `lxd-agent` answers inside a virtual machine, so that `exec` and `file` work; an instance that stops meanwhile, and stays so for about 30 seconds, is started again once, and a second stop fails with `lxd`. A running instance returns `ipv4`, its first global IPv4 address, and `addresses`, its global addresses by interface as the instance names them (`enp5s0` in a virtual machine); both are empty until it has an address, which a fixed `ipv4.address` on its `nic` device gives at once.

### 4.2 Inside instances, and snapshots

| Operation | Idempotent | What |
| --- | --- | --- |
| `lxd.snapshot(lx, instance, name, state, stateful)` | Yes | Create or delete a snapshot |
| `lxd.restore(lx, instance, snapshot)` | No | Return the instance to a snapshot |
| `lxd.exec(lx, instance, argv, env, secret_env, user, cwd)` | No | Run a command through LXD, not SSH; gives `rc`, `stdout`, `stderr`. Non-interactive, with recorded output, so no websocket |
| `lxd.exec_query(lx, instance, argv, ...)` | Yes | The same, for a command that only looks, such as `cloud-init status --wait`: it never counts as a change, and runs in check mode too |
| `lxd.file_put(lx, instance, path, data, secret_data, mode, uid, gid)` | Yes | Write a file inside the instance, if its content differs |
| `lxd.file_get(lx, instance, path)` | Read-only | Read a file, such as a host key |
| `lxd.info(lx, kind, name)` | Read-only | An object as LXD returns it |

### 4.3 The rest of the API

`lxd.object(lx, path = "network-acls", name, body, state)` manages any collection whose objects are created with `POST`, changed with `PUT` (the object read, with the fields of `body` put in: LXD's `PATCH` of a group adds permissions instead of setting them) and deleted with `DELETE`, comparing only the fields of `body`, lists in any order; `create_body` holds fields sent only when the object is created, never compared or changed, for what LXD takes at creation and gives back under another name or not at all (an identity's `certificate`, read back as `tls_certificate`). It covers the long tail (network ACLs, forwards, zones, buckets) without an operation for each, at the price of no schema. `lxd.query(lx, path)` is a `GET` of any path.

### 4.4 Fleet source

The plugin is also a fleet source (spec §5): with `fleet: [fleet.star, "plugin:lxd"]` in `sidera.yaml`, or `-f plugin:lxd`, the instances of a project are hosts of the fleet. The source reads; it never changes an instance. A project that does not exist yet gives an empty fleet, so that the course that makes it can run: a host the course names is then unknown, as in any empty fleet. Its settings are under `sources.lxd`:

```yaml
sources:
  lxd:
    socket: /var/snap/lxd/common/lxd/unix.socket   # or url, client_cert, client_key, server_cert
    project: sidera-lab
    select: user.sidera-lab                      # only the instances where this key is "yes"
    user: deploy
    become: sudo
```

| Setting | Meaning |
| --- | --- |
| `socket`, `url`, `client_cert`, `client_key`, `token`, `server_cert`, `project`, `timeout` | As the arguments of `lxd.connect` (§3); `client_key` is a secret |
| `select` | A config key: only the instances where it is `yes` are hosts. Default: every instance of the project |
| `status` | The statuses of the instances that are hosts. Default `[Running]` |
| `user`, `become` | Of every host, unless the instance says otherwise (below) |
| `host_keys` | Read each instance's host keys (below). Default `true` |

Each instance that passes `select` and `status` becomes one host:

| Field of the host | From |
| --- | --- |
| `name` | The instance's name |
| `address` | `user.sidera.address`, else the instance's first global IPv4 address, as `lxd.instance` gives it (§4.1). An instance with neither is a host with no address, marked `unreachable` with the reason (core spec §5): it is listed, never dialled, and each operation on it fails as unreachable, naming it. The fleet is not smaller, and the other hosts and the courses that call LXD's API, such as one that removes the instance, still run |
| `port` | `user.sidera.port`, else the default |
| `user`, `become` | `user.sidera.user` and `user.sidera.become`, else the settings |
| `groups` | Those of `user.sidera.groups` (comma-separated), then the instance's profiles, then its type (`container` or `virtual-machine`) |
| `vars` | One string per key `user.sidera.var.<name>`, as `<name>`, which must be an identifier; and `lxd_project`, `lxd_type`, `lxd_architecture`, `lxd_os` and `lxd_release` (from `image.os` and `image.release`) |
| `host_keys` | The files `/etc/ssh/ssh_host_*_key.pub` of a running instance, read through LXD's file API (through the agent in a virtual machine), at most 16 KiB each. None when `host_keys` is `false`, or when the instance has none, or no agent: the host is then checked against `known_hosts` |

The source declares every group its hosts name, without variables; a group of the same name in `fleet.star` fails the fleet build ("declared twice"), so that it is never unclear where a group comes from. Hosts and groups are sorted by name. A setting or a key with a value that does not parse (a port that is not a number, a name that is not an identifier) fails `List`, naming the instance and the key. No secret travels through `user.sidera.*`: config keys are readable by anyone with access to LXD, and B-9 keeps passwords in `fleet.star`.

## 5. Courses (target)

`template.render`, `read` and `zip` stand for what the language offers; check their names when the code is written.

The lab of `sidera-lab.md`, `test/lab/lab.star`, instead of `lab.sh up`:

```python
load("@op//lxd", "lxd")
load("@op//local", "local")
load("machines.star", "MACHINES")   # [{"name": "ubuntu", "image": "ubuntu:24.04", "address": "10.247.0.10", "snapshot": True, "data_disk": "6GiB"}, ...]

PARAMS = params(storage = param.string(default = ""))   # a directory with room; empty: LXD's default

def main(ctx):
    lx = lxd.connect(project = "sidera-lab", owner = "user.sidera-lab")

    lxd.project(lx, name = "sidera-lab", features = {"images": False, "profiles": True})
    lxd.storage_pool(lx, name = "sidera-lab", driver = "dir", source = ctx.params.storage)
    lxd.network(lx, name = "srlab0", config = {"ipv4.address": "10.247.0.1/24", "ipv4.nat": "true", "ipv6.address": "none"})
    lxd.profile(lx, name = "lab", devices = {
        "root": {"type": "disk", "path": "/", "pool": "sidera-lab", "size": "8GiB"},
        "eth0": {"type": "nic", "network": "srlab0"},
    })

    keys = join([spawn(machine, lx, m) for m in MACHINES])  # in parallel
    # what the tests and later courses trust: written once, read through the agent
    local.write(dest = ".state/known_hosts", mode = "0600", overwrite = True,  # new keys after a rebuild
                content = "".join(["%s %s\n" % (m["address"], k) for m, k in zip(MACHINES, keys)]))

def machine(lx, m):
    devices = {}
    if "data_disk" in m:
        lxd.storage_volume(lx, pool = "sidera-lab", name = m["name"] + "-data", content_type = "block", size = m["data_disk"])
        devices["data"] = {"type": "disk", "pool": "sidera-lab", "source": m["name"] + "-data"}

    vm = lxd.instance(lx, name = m["name"], image = m["image"], type = "virtual-machine",
                      profiles = ["lab"], devices = devices,
                      config = {"cloud-init.user-data": template.render(local.read(src = "user-data.yaml").out.content, key = local.read(src = ".state/id_ed25519.pub").out.content)},
                      state = "running", wait_agent = True)

    if vm.changed:
        lxd.exec(lx, instance = m["name"], argv = ["cloud-init", "status", "--wait"])

    # the host key through the agent, not the network: no one in the middle
    key = lxd.file_get(lx, instance = m["name"], path = "/etc/ssh/ssh_host_ed25519_key.pub").out.content
    if m.get("snapshot"):
        lxd.snapshot(lx, instance = m["name"], name = "baseline")
    return key
```

`reset.star`, instead of `lab.sh reset [NAME...]`:

```python
load("@op//lxd", "lxd")
load("machines.star", "MACHINES")

PARAMS = params(only = param.list(of = "string", default = []))

def main(ctx):
    lx = lxd.connect(project = "sidera-lab", owner = "user.sidera-lab")
    for m in MACHINES:
        if ctx.params.only and m["name"] not in ctx.params.only:
            continue
        if m.get("snapshot"):
            lxd.restore(lx, instance = m["name"], snapshot = "baseline")
            lxd.instance(lx, name = m["name"], state = "running", wait_agent = True)
```

`down.star`, instead of `lab.sh down`. The required parameter is the confirmation; `owner` keeps it from deleting what the lab did not make:

```python
load("@op//lxd", "lxd")
load("machines.star", "MACHINES")

PARAMS = params(destroy = param.string(enum = ["sidera-lab"]))   # no default: -p destroy=sidera-lab

def main(ctx):
    lx = lxd.connect(project = "sidera-lab", owner = "user.sidera-lab")
    join([spawn(lambda m: lxd.instance(lx, name = m["name"], state = "absent"), m) for m in MACHINES])
    for m in MACHINES:
        lxd.storage_volume(lx, pool = "sidera-lab", name = m["name"] + "-data", state = "absent")
    lxd.profile(lx, name = "lab", state = "absent")
    lxd.network(lx, name = "srlab0", state = "absent")
    lxd.storage_pool(lx, name = "sidera-lab", state = "absent")
```

Provisioning, then configuring over SSH. `host_key` is the argument of `host()` that spec §5 and §10 describe; its code is step 5 of §8.

```python
load("@op//lxd", "lxd")
load("@op//local", "local")
load("@op//pkg", "pkg")

def main(ctx):
    lx = lxd.connect(project = "web", owner = "user.managed-by-sidera")
    lxd.instance(lx, name = "web-01", image = "images:debian/12/cloud", type = "virtual-machine",
                      config = {"cloud-init.user-data": local.read(src = "web-user-data.yaml").out.content}, state = "running", wait_agent = True)
    # the cloud images of Debian have no sshd: web-user-data.yaml has packages: [openssh-server]
    lxd.exec(lx, instance = "web-01", argv = ["cloud-init", "status", "--wait"])
    key = lxd.file_get(lx, instance = "web-01", path = "/etc/ssh/ssh_host_ed25519_key.pub").out.content

    ipv4 = lxd.instance(lx, name = "web-01", type = "virtual-machine").out.ipv4   # again: cloud-init is done, so is DHCP
    web = host("web-01", address = ipv4, user = "deploy", host_key = key)
    wait_for(web, condition = "ssh", timeout = "5m")
    pkg.package(web, name = "nginx", _become = True)
```

## 6. Threat model

| Threat | Mitigation | Residual risk |
| --- | --- | --- |
| The plugin holds root of the LXD host: access to the socket, or a trusted client certificate, is root there | Spec §9: pinned by hash, an empty environment, secrets for declared endpoints only | A faulty or malicious plugin does whatever LXD allows. `owner` guards against mistakes, not against the plugin |
| A course deletes or changes what it does not own (another project, a production instance) | `owner`: objects without the key are never changed or deleted; `project` is explicit; no operation acts on all objects at once | Without `owner`, the course can touch every object of the project. A tag is only a config key: anyone with access to LXD can set it |
| Someone in the middle answers for a remote LXD | HTTPS only with a pinned `server_cert`; no plain HTTP, no trust on first use | Whoever holds the private key of the server |
| The client key, or a secret given to `exec` or `file_put`, leaks | Secrets in `secret_env`, `secret_data` and `client_key` go to the redactor; they never appear in results or events; the key stays in the plugin's memory | `exec` output that transforms a secret is not recognised (spec §9) |
| A hostile or broken server sends huge or malformed answers | LXD's client decodes the API; the plugin bounds what it reads itself (`exec` output, files) and has fuzz targets for it | The client's own limits |
| A long operation hangs a run | Every wait has the operation's deadline; on cancel, the plugin cancels the LXD operation (`DELETE /1.0/operations/{id}`) when it can | Some LXD operations cannot be cancelled: they finish after the run |
| Someone with access to LXD changes an instance's `user.sidera.*` keys, to send a course to another address or another user | Spec §5: the fleet is frozen and shown by `sidera fleet show`; host keys read through LXD bind the name to the instance they were read from | Access to LXD is root on the LXD host already (first row) |
| The source vouches for the wrong host key | Keys are read through LXD's API, never over the network SSH uses; spec §10, a fleet source's keys | Root inside an instance can put any key in its own files: it is that instance's key |
| A course's instance is built from an image someone replaced | `image` takes a fingerprint as well as an alias; images come from the server the course names, over HTTPS | An alias trusts that server |

## 7. Tests

- **Unit**: an `httptest` fake of the API answers the plugin's requests, both sync and async, with `ETag`s and errors. Every operation passes the idempotency harness of `pkg/sdk/sdktest` against it.
- **Fuzz**: whatever the plugin parses itself, such as `exec` output and files read from instances (AGENTS rule 9); LXD's client parses the API.
- **Fleet source**: the fake of the API gives instances of every kind (no address, a bad port, a key that is not a public key, a stopped VM without agent), and the answers are compared with goldens; `List` passes twice, with the same answer.
- **Lab** (`make lab-lxd`, needs LXD): a project of its own, `sidera-plugin-test`, with the tag, created and destroyed by the test; every operation twice, the second changing nothing; `owner` refusing an untagged object; a container and a virtual machine. It never touches another project.
- **Acceptance**: `test/lab/lab.star` builds the lab of `sidera-lab.md` and `make lab-vms` passes on it, as on `lab.sh`.

## 8. Plan

Each step ends with its tests, lint, scans and docs, in a pull request of its own.

| Step | Content | Done when |
| --- | --- | --- |
| 0 | The repository: build, CI, scans, signing, a binary that serves an empty plugin and answers `version` | CI is green; `sidera plugin install` accepts the binary |
| 1 | `lxd.connect` (socket and HTTPS) on LXD's client, `lxd.query`, `lxd.info`; `ETag`s; tests against a fake of the API | `lxd.info` reads a real project in the lab test, over the socket and over HTTPS (the same LXD, through its HTTPS listener and a trusted client certificate) |
| 2 | Objects without a lifecycle: `project`, `network`, `storage_pool`, `storage_volume`, `profile`, with `owner` and diffs | Each passes the harness against the fake and against LXD |
| 3 | `lxd.instance`: create from an image, config and devices, running, stopped and absent, `wait_agent` | A container and a VM go through every state twice |
| 4 | `snapshot`, `restore`, `exec`, `file_put`, `file_get`, and `lxd.object` | The lab test covers them; secrets are absent from events |
| 5 | Core: `host(..., host_key = ...)`, a host whose key a course supplies (spec §5 and §10) | A course makes a VM, reads its key through the agent, and logs in over SSH with strict checking |
| 5b | Core: `local.write`, a file of the project written by a course (spec §6 and §10); sidera 0.0.3 | A course writes `.state/known_hosts`; `dest` outside the project is refused, and so is a different file already there without `overwrite = True` |
| 6 | `test/lab/lab.star` replaces `lab.sh up`, `reset` and `down`; then the scripts of ligo and veho | `make lab-vms` passes on the lab the course built |
| 7 | Release 0.0.1 of the plugin, `plugin install` documented in both READMEs | A signed release has `sidera-lxd` for Linux |
| 8 | Core: `host_keys` of a host from a fleet source (spec §5, §9 and §10): a field of `Host` in the protocol and of `sdk.FleetHost`; sidera 0.2.0 | A test plugin's keys are checked strictly in `make lab`; a bad key fails the fleet build, naming the plugin and the host |
| 9 | The fleet source of §4.4; plugin 0.0.2, whose descriptions and errors say "course", not "play" | `sidera fleet show -f plugin:lxd` in the plugin's lab test lists its instances with their keys, and a course logs in to them with strict checking and no `known_hosts` |
| 10 | The sidera lab takes its fleet from the plugin: `fleet: [plugin:lxd]`, without `fleet.star` and `.state/known_hosts` | A night run of `make lab-vms` passes, as in step 6 |
| 11 | Core, for the veho lab as courses: `jump` of a runtime `host()` takes a `Host` value; `template.render` with secrets returns a secret (spec §4, §5); sidera 0.3.0 | A course makes a VM, then a container inside it, and configures the container through the VM with a file whose template holds a password, which no event shows |

Step 6 depends on steps 5 and 5b, and runs on released binaries: sidera 0.0.3 and the plugin 0.0.1. Steps 1 to 4 do not. Step 9 depends on step 8 (sidera 0.2.0), and step 10 on step 9 (plugin 0.0.2).

### Step 6 in detail

`lab.star`, `reset.star` and `down.star` do what `lab.sh up`, `reset` and `down` do, with the same results:

- The objects of `lab.env`: project `sidera-lab`, network `sr-lab` (`10.247.0.0/24`, `dns.domain=sidera.lab`), pool `sidera-lab` of driver `LAB_STORAGE_DRIVER` (`dir` on a directory, or `zfs` on a dataset) at `LAB_STORAGE_SOURCE`, the root disk in the project's default profile, all tagged `user.sidera-lab`.
- The machines of `machines.star` (name, image, address, snapshot, data disk), as virtual machines with `limits.cpu`, `limits.memory` and `security.secureboot=false`, a fixed `ipv4.address` on `eth0`, and the cloud-init of `lab.sh`: user `deploy` with the lab's key, `sudo` or `doas` (Alpine), the Arch mirror, `openssh` where it is a package of its own.
- Then `prepare.star`, a snapshot `baseline` of the stopped machines of `LAB_SNAPSHOTS`, and `fstrim` after each start. `reset` restores the snapshots, makes the data disks again, and makes the machines without a snapshot again.
- The host keys, read through the agent, go to `.state/known_hosts` with `local.write`, where `TestMachines`, `sidera.yaml` and `prepare.star` find them.

`lab.sh` keeps what a course does not do: the preflight (`/dev/kvm`, memory, disk, the tag on existing objects), the lab's SSH key (`ssh-keygen`), `status`, `ssh`, `stop` and `test`; `up`, `reset`, `down` and `start` call the courses. `baseline.star` saves the snapshots once `prepare.star` has run. The courses of `test/lab` are the reference; the samples above are sketches of them. `down` passes `-p destroy=sidera-lab` after the prompt.

The courses are developed against a project of their own, `sidera-lab-dev` on `10.246.0.0/24`, with one machine with a snapshot and one without. The acceptance is a night run (AGENTS.md rules 14 and 15): `lab.sh down` of the lab `lab.sh` built, `lab.sh up` through the courses, `make lab-vms`.

## 9. Open questions

1. **Incus.** Same plugin with `lxd.connect(flavour = "incus")`, a plugin of its own, or not at all. Incus's client is a fork of LXD's, under Apache-2.0.
2. **Images as objects** (`lxd.image`: copy, alias, publish an instance), needed if a lab builds its own images.

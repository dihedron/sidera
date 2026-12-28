# Courses for the whole life of a service: setup, install, upgrade, uninstall, teardown

- **Status:** Approved, 2026-12-27. Requested on the same day. Done: the library has all courses since 0.12.0
- **Repositories:** `sidera` (four operations, and the field `ssh_key` of a host), `sidera-module-library` (the courses)
- **Related specs:** `sidera-module-composition.md`, `sidera-lxd-nodes.md`, `sidera-core-engine.md` §3 and §15

## 1. Goal

Whoever takes a project can make its machines, install the software, upgrade it, remove it and delete the machines, with sidera alone and with the same five commands in every project. Today a person makes keys, certificates and passwords by hand, the modules install and do not uninstall, and only `kafka` and `etcd` describe an upgrade.

## 2. The five courses

| Course | What it does | What it makes or removes |
| --- | --- | --- |
| `setup.star` | Prepares the machines | SSH key pair, project, network, machines, `fleet.star` |
| `install.star` | Installs the software, on the machines it is given or on those of `setup` | Certificates, passwords, packages, configuration, services |
| `upgrade.star` | Takes the software to the version asked for, one host at a time, and stops at the first host that does not come back | Packages |
| `uninstall.star` | Removes the software | What `install` made on the hosts; the data, certificates and passwords there only with `-p data=true`. The CA and the passwords in the project stay |
| `teardown.star` | Deletes the machines | What `setup` made |

`status.star`, which changes nothing, goes with them where a service has a state worth showing. A project adds courses of its own, such as `stop-leader.star`.

```
sidera course apply install.star                        # setup, then install
sidera course apply install.star -p hosts=group:db      # on hosts of the fleet; no setup
sidera course apply upgrade.star -p version=17.13
sidera course apply uninstall.star                      # the data stay
sidera course apply teardown.star -p project=shop       # the name, to confirm
```

- **Each of them can be repeated.** `install` after `install` changes nothing; `uninstall` and `teardown` find nothing to do the second time.
- **`install` without `hosts` calls the function of `setup`** and goes on with the hosts it returns, in the same run. As `setup` changes nothing the second time, this is also how to repeat an `install`.
- **What belongs to the machines is made by `setup`, what belongs to the software by `install`.** So software on machines that somebody else made has its keys and passwords too, and `teardown` never has to know the software.
- **To delete for good takes a confirmation:** `teardown` wants the name of the project, and `uninstall -p data=true` the name of the cluster in `-p confirm=`.
- **No course deletes files of the project.** The CA, the passwords and the SSH key stay in `secrets/`; whoever runs the course deletes them by hand, once the cluster is gone for good. So a wrong run cannot lose the only copy of a key, and a course from Git needs no operation that deletes in the project.

## 3. Keys, passwords and certificates

A course sees no randomness, and must not (core engine §3): what a module cannot compute comes from an operation, and an operation has to be safe to repeat. So there is no `random()`. Each operation keeps a file that holds something random, and makes it only if it is missing.

**A host makes its own private key**, with `openssl` in a script of the module (`cmd.ensure`), and the key never leaves it. The module reads the public key back, and the controller signs a certificate for it. What several hosts share, or what is needed before there is a host, is made on the controller. The plugin `std` gets four operations, next to `local.read` and `local.write`:

| Operation | Keeps | Returns |
| --- | --- | --- |
| `local.ssh_key(dest, comment)` | An Ed25519 key pair, `dest` and `dest.pub` | The public key |
| `local.password(dest, length = 32)` | A password of letters and digits | The path |
| `local.ca(dest, name, days = 3650)` | A CA, `dest.key` and `dest.crt`; ECDSA P-256 | Its certificate |
| `local.certificate(dest, ca, public_key, name, names, addresses, days = 365)` | A certificate for a server and a client, signed by that CA | The certificate |

- They write in the project only, below a directory such as `secrets/`: keys and passwords with mode `0600`, a new directory with `0700`. The library writes a `.gitignore` there.
- **A key or a password that is there is never replaced**, so the second run changes nothing. A certificate is made again, for the same key, when less than a third of its life is left, or when its public key, its name or its addresses are others. One that another CA signed is refused.
- **The names on a certificate come from the course**, never from the host: the host gives a public key, and no signing request. So a host that was taken over cannot ask for the name of another.
- They return public parts and paths only. The course uses `secret("file:secrets/postgres")`, as today, so nothing secret passes through the program, the logbook or the database of runs.
- They use Go's libraries, and need no `openssl` or `ssh-keygen` on the controller.
- A project that has Vault, OpenBao or SOPS gives references instead, and nothing is made: every secret parameter still takes `vault:...`. Certificates and keys made elsewhere are still accepted.

An operation that runs any command on the controller would do as well, and is not proposed: a module from Git could then do anything with the rights of whoever runs it.

### 3.1 The key to log in with

`install` goes on with the machines that `setup` made in the same run, and logs in to them with the key that `setup` made. The keys of `ssh.identities` are read when a run starts, before there is such a key. So a host says which key is its own:

```python
host("db-1", address = ip, user = "ubuntu", ssh_key = secret("file:secrets/ssh"))
```

- **Where:** `ssh_key` is an argument of `host()` and `group()`, a field of the JSON fleet, and `SSHKey` of a host that a fleet plugin lists. It merges as `password` does. It takes a reference to a secret, never the key itself, so the key can also come from Vault, OpenBao or SOPS.
- **When:** sidera reads it when it connects to the host. A key that is not there yet fails that operation only, and a later one reads it again.
- **Only that key** is offered to the host: neither `ssh.identities` nor the agent. If the host refuses it, the login fails, and the error names the reference and the fingerprint. A `password` that the fleet names as well is still used, since some servers want both.
- A jump host is reached with its own `ssh_key`, or as today if it has none.
- A key with a passphrase is refused: nobody is asked for one. A certificate next to the file is not read (B-26).
- Hosts without `ssh_key` behave as before.

## 4. In the library

- Each module of a service has the functions `install()`, `upgrade()` and `uninstall()`, and the courses of the same names.
- Names change once, before 1.0: `MODULE/main.star` becomes `install.star`; in `lxd-nodes`, `main.star` becomes `setup.star`, and `teardown.star` is new. `down.star`, which deletes machines by name, stays.
- The modules that take a certificate and a key for each host also make them on the host, when none are given.
- `patroni-lxd` has all five, and is the example to copy for a project of one's own: its files are a few lines that call the modules.
- The `cis` modules have no `uninstall`: a hardened host is not turned back, and the manual says so.

### 4.1 Upgrades

| Module | How |
| --- | --- |
| `etcd` | One member at a time, one minor version at a time, the leader last; healthy before the next |
| `patroni` | Minor versions of PostgreSQL and Patroni: the standbys first, then a switchover, then the old leader. A new major version of PostgreSQL is refused: it needs `pg_upgrade` and a stop, and a spec of its own |
| `kafka` | As the manual says today, with the metadata version raised by `-p finalize=true` |
| `openbao` | The standbys first, then the active one steps down. Unsealing needs people, or auto-unseal: the course waits, and says for what |
| `keycloak` | Patch versions one at a time; a minor version stops the cluster, as Keycloak asks |
| `openldap` | One replica at a time |

`upgrade` refuses a version older than the one installed, and refuses to begin on a cluster that is not whole. It takes no backup: it says so, and wants `-p backup_taken=true` where a downgrade is not possible afterwards.

### 4.2 Courses to look after a cluster

A module of a cluster has three more, which `patroni` gets first and the others later (asked for on 2026-12-27):

| Course | What it does |
| --- | --- |
| `status.star` | Says which member leads and how each one is; changes nothing |
| `stop.star -p node=NAME` | Takes any member out until `rejoin`; `node=leader` is the one that leads. If it leads, it hands the lead over first |
| `rejoin.star -p node=NAME` | Brings it back, and waits until it has caught up |

- They work through the service, over SSH, so on any hosts. They belong to the module of the software: `patroni-lxd` has none of its own. To try out a machine that dies, `lxd-nodes/power.star` cuts its power.
- `stop` refuses, with nothing changed, when less than a majority of the members would work without that one.
- A member that is stopped stays so after a restart of its host: only `rejoin` brings it back.
- A member that was out for too long to catch up is copied again only with `-p reinit=true`, as that deletes its copy.

## 5. Threat model

| Threat | Mitigation |
| --- | --- |
| Secrets on the controller are committed to Git | `.gitignore` in the directory, mode `0600`; the manual recommends Vault or SOPS for more than a trial |
| A module from Git makes the operator overwrite a file | The operations replace no key and no password, refuse a file that they did not make, and write below the project only, as `local.write` |
| The CA's key stays on the controller, and signs for anyone who reads it | A CA for each cluster, in a directory that Git ignores; the manual says to delete it when the cluster is gone. An organisation gives certificates of its own CA |
| A host that was taken over asks for a certificate of another host | It gives a public key only; names and addresses come from the course and the fleet |
| A module from Git signs a certificate with the project's CA | It can, as it can read any file of the project with `local.read`: review a module before pinning it |
| The private key of `ssh_key` shows in a log, an event or an error | It is a secret: masked before use, never sent to the host, and no error quotes a value that is not a key |
| A host that was taken over learns which other keys the operator has | Only the `ssh_key` is offered to it |
| A login works with a key that nobody meant, and hides that the right one is wrong | No other key is tried |
| A fleet plugin that was taken over names a key of the project for a host of its own | `sources.NAME.secrets` allows references by prefix, none by default. The host sees a signature, never the key |
| `teardown` or `uninstall` on the wrong target | The confirmation; only what carries the module's mark; `simulate` first |
| `uninstall` removes a package that something else on the host needs | Only the packages the module declares in `TOOLS`; no removal of dependencies |
| An upgrade that breaks halfway leaves two versions | It stops at the first host that is not healthy and names it; run again, it goes on from there |

## 6. Steps

Each can be used without the next:

1. sidera: the four operations, in 0.17.0.
2. sidera: `ssh_key`, in 0.18.0.
3. Library: `setup` and `teardown` in `lxd-nodes`, the new names, and all five courses for `etcd`, `patroni` and `patroni-lxd`. On the lab: each course twice; an upgrade under a client that writes; an uninstall and an install again on the same data.
4. `kafka` and `openbao`, then `openldap`, `keycloak` and `iam`, each on the lab with every system it supports.

## 7. Decisions

Taken on 2026-12-27:

1. sidera gets operations that make keys, passwords and certificates, and none that runs a command on the controller. Hosts make their own private keys.
2. `uninstall` keeps the data, the certificates and the passwords unless told otherwise.
3. `main.star` becomes `install.star`, and `setup.star` in `lxd-nodes`, with no file left at the old name.
4. A host names the key to log in with, as `ssh_key`, a reference to a secret.
5. Marks that tell operations that read, that keep a state and that act apart are B-52, and nothing here waits for them.

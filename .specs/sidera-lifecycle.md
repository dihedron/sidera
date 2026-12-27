# Courses for the whole life of a service: setup, install, upgrade, uninstall, teardown

- **Status:** Draft, 2026-12-27. Requested on the same day
- **Repositories:** `sidera` (three operations), `sidera-module-library` (the courses)
- **Related specs:** `sidera-module-composition.md`, `sidera-lxd-nodes.md`, `sidera-core-engine.md` §3 and §15

## 1. Goal

Whoever takes a project can make its machines, install the software, upgrade it, remove it and delete the machines, with sidera alone and with the same five commands in every project. Today a person makes keys, certificates and passwords by hand, the modules install and do not uninstall, and only `kafka` and `etcd` describe an upgrade.

## 2. The five courses

| Course | What it does | What it makes or removes |
| --- | --- | --- |
| `setup.star` | Prepares the machines | SSH key pair, project, network, machines, `fleet.star` |
| `install.star` | Installs the software, on the machines it is given or on those of `setup` | Certificates, passwords, packages, configuration, services |
| `upgrade.star` | Takes the software to the version asked for, one host at a time, and stops at the first host that does not come back | Packages |
| `uninstall.star` | Removes the software | What `install` made; the data, certificates and passwords only with `-p data=true` |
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

## 3. Keys, passwords and certificates

A course sees no randomness, and must not (core engine §3). A result that a module cannot compute comes from an operation. The plugin `std` gets three, on the controller, next to `local.read` and `local.write`:

| Operation | Makes |
| --- | --- |
| `local.ssh_key(dest)` | An Ed25519 key pair, `dest` and `dest.pub` |
| `local.password(dest, length = 32)` | A password of letters and digits |
| `local.certificate(dest, name, addresses, ca = None, days = 365)` | `dest.key` and `dest.crt`, signed by the CA of `ca`; without `ca`, a CA, of ten years unless `days` says otherwise. ECDSA P-256 |

- They write in the project only, below a directory such as `secrets/`, with mode `0600`, and `0700` for the directory. The library writes a `.gitignore` there.
- **A key or a password that is there is never replaced**, so the second run changes nothing. Only a certificate is made again, with the same key: when less than a third of its life is left, or when its name or addresses are others.
- They return paths and public parts only. The course uses `secret("file:secrets/postgres")`, as today, so nothing secret passes through the program or the logbook.
- They use Go's standard library, and need no `openssl` or `ssh-keygen`.
- A project that has Vault, OpenBao or SOPS gives references instead, and nothing is made: every secret parameter still takes `vault:...`.

An operation that runs any command on the controller would do as well, and is not proposed: a module from Git could then do anything with the rights of whoever runs it.

## 4. In the library

- Each module of a service has the functions `install()`, `upgrade()` and `uninstall()`, and the courses of the same names.
- Names change once, before 1.0: `MODULE/main.star` becomes `install.star`; in `lxd-nodes`, `main.star` becomes `setup.star`, and `teardown.star` is new. `down.star`, which deletes machines by name, stays.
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

## 5. Threat model

| Threat | Mitigation |
| --- | --- |
| Secrets on the controller are committed to Git | `.gitignore` in the directory, mode `0600`; the manual recommends Vault or SOPS for more than a trial |
| A module from Git makes the operator overwrite a file | The three operations replace no key and no password, refuse a file that they did not make, and write below the project only, as `local.write` |
| The CA's key stays on the controller, and signs for anyone who reads it | A CA for each project; `uninstall -p data=true` deletes it. An organisation gives certificates of its own CA |
| `teardown` or `uninstall` on the wrong target | The confirmation; only what carries the module's mark; `simulate` first |
| `uninstall` removes a package that something else on the host needs | Only the packages the module declares in `TOOLS`; no removal of dependencies |
| An upgrade that breaks halfway leaves two versions | It stops at the first host that is not healthy and names it; run again, it goes on from there |

## 6. Steps

Each can be used without the next:

1. sidera: the three operations, in 0.17.0.
2. Library: `setup` and `teardown` in `lxd-nodes`, the new names, and all five courses for `etcd`, `patroni` and `patroni-lxd`. On the lab: each course twice; an upgrade under a client that writes; an uninstall and an install again on the same data.
3. `kafka` and `openbao`, then `openldap`, `keycloak` and `iam`, each on the lab with every system it supports.

## 7. Decisions to take

1. **The three operations in sidera** (section 3), rather than keys made by hand or by a command on the controller. Recommended: yes.
2. **`uninstall` keeps the data** unless told otherwise. Recommended: yes.
3. **`main.star` becomes `install.star` or `setup.star` in the library**, with no file left at the old name. Recommended: yes, as nothing is released as 1.0.

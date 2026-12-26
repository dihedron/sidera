# Modules made of modules

- **Status:** Approved, 2026-12-26
- **Backlog:** B-41
- **Repository:** `sidera-module-library`; the engine needs no change
- **Related specs:** `sidera-module-platforms.md`, `sidera-versions.md`, `sidera-bsd.md`

## 1. Goal

One module installs one product. A module for a whole service loads those it needs and wires them together, so that etcd, OpenLDAP or Keycloak can also be used alone or in another service.

| Today | After |
|---|---|
| `lib/platform.star`, loaded by every service module | `platform/platform.star`, a module like the others, with its manual |
| `iam/openldap.star`, one host | `openldap/`: one host, or a cluster |
| `iam/keycloak.star`, one host, embedded database | `keycloak/`: one host, or a cluster on PostgreSQL |
| `iam/site.star` applies both, side by side | `iam/` loads `openldap/` and `keycloak/`, sets up both, then wires them |
| `patroni/cluster.star` installs etcd too | `etcd/` installs etcd; `patroni/` loads it |

## 2. Names

- A module's directory is its product: `etcd/cluster.star` holds the functions, `etcd/main.star` the course to apply as it is.
- `site.star` becomes `main.star` in every module, and in the manual and the examples of sidera. The engine gives neither name a meaning: a course is the file that is named, and its function `main`. `site.star` came from Ansible's `site.yml`, and says less.
- All paths change in one release of the library, 0.7.0, whose notes list the old and the new ones. No file stays at an old path.

## 3. etcd

`cluster(hosts, settings(...))` makes a cluster of one, three or five members and returns its endpoints.

- **Mutual TLS** between members and for clients. Today etcd's traffic is plain HTTP, a known limit in Patroni's manual: anyone who reaches port 2379 can change who leads the PostgreSQL cluster.
- It runs wherever its binaries do: the Linux families, Alpine included, and FreeBSD, which packages it. OpenBSD and NetBSD are refused.
- Patroni takes the endpoints and a client certificate. `patroni/main.star` still puts an etcd member on each PostgreSQL host by default; a parameter names other hosts.
- **Clusters made by 0.5.0 or earlier** have the unit `patroni-etcd` and plain HTTP. The state in etcd can be made again from PostgreSQL's own data, so the plan is to pause Patroni, start the new etcd, and point Patroni at it. The lab proves this first; if it does not hold, such a cluster is refused with the reason, before anything changes.

## 4. OpenLDAP

`directory(hosts, settings(...))` takes one host as today, or two or three that replicate to each other (multi-provider `syncrepl`, over TLS, with an account of its own). Each member accepts writes; clients name all of them and use the first that answers.

## 5. Keycloak

`keycloak(hosts, settings(...))` takes one host as today, or two or more. A cluster needs three things that one host does not:

- **A PostgreSQL database**, as the embedded one belongs to one process. Any will do, such as a cluster of `patroni/`.
- **Traffic between the members**, encrypted, for sessions and caches: mutual TLS on port 7800, with certificates that Keycloak makes and hands out through the database, where the members also find each other. The module checks that they reach each other.
- **One address for clients**, in front of all of them. The module does not install a load balancer: `hostname` names the one there is.

## 6. IAM

`iam/main.star` loads the two, and `patroni/` when Keycloak is a cluster and no database is given:

1. the directory;
2. the database, if it is to be made;
3. Keycloak;
4. the wiring: the realm, and in it the federation with every member of the directory, through an LDAP account that can only read.

The wiring uses Keycloak's administration API and compares before it changes, so a second run changes nothing and a new address or password is applied. The API never shows the stored password: Keycloak is asked to log in to the directory with it. Today it is part of a realm file that Keycloak imports once, and later changes do nothing.

## 7. Threat model

| Threat | Mitigation |
|---|---|
| Someone on the network changes etcd's state | Mutual TLS, with a CA that signs only for etcd if the operator gives one |
| A stolen replication or federation account changes the directory | Accounts of their own: the federation's only reads, the replication's reads everything and writes nothing |
| Passwords reach logs or the process list | They are secrets of the course, given through `secret_env` or files, never as arguments |
| Members of a Keycloak cluster accept a stranger | Encrypted and authenticated traffic between members; the ports listed in the manual, for the firewall. Who reads Keycloak's database can join: it is reached over TLS, with a password of its own |

## 8. Order of work

1. The moves and the names, with no change in what the modules do; etcd out of `patroni/`, with mutual TLS. Release 0.7.0.
2. OpenBao on the BSDs (`sidera-bsd.md` §7), on the new layout.
3. The clusters of OpenLDAP and of Keycloak, and the wiring. Release 0.9.0.
4. `kafka` and `iam` on the BSDs that have the software.

## 9. Acceptance

- Each module applies alone, and through the module that loads it, on every system it supports; a second run changes nothing.
- The drills: a PostgreSQL cluster survives the loss of an etcd member; a directory of three and a Keycloak of two each lose a member while a user logs in and changes a password.
- A Patroni cluster made by 0.5.0 is moved without losing a row, or is refused before anything changes.
- A change of the federation's password is applied by a second run.

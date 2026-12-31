# Identity of runs, and SSH certificates

Status: **proposed**, 2026-12-31. Backlog B-3 and B-26. It answers the open question of `sidera-core-engine.md` §14 on workload identity, and replaces its §15.

## 1. Why

Today sidera needs keys that last:

- **To the hosts:** an SSH private key, in a file or in a store. Whoever copies it can sign in to every host until somebody notices and changes it everywhere.
- **To the store:** OpenBao or Vault gives its secrets for a token or the secret ID of an AppRole, which lie on the disk of the controller. With `sidera serve`, all voyages share them. A voyage that updates the web servers can read the password of the database.

After this:

- sidera makes an SSH key in memory for each run, and the store signs a certificate for it that is good for minutes.
- A run proves to the store who it is: which project, voyage and commit, and who asked for it. The store decides what this voyage may read. Nothing that lasts lies on the disk for it.

There are two parts. Each is useful without the other.

## 2. SSH certificates

### In `sidera.yaml`

```yaml
ssh:
  certificates:
    - signer: vault:ssh/sign/deploy    # a backend of a plugin, and its path
      hosts: group:linux               # as --limit; all, if left out
      ttl: 15m
```

For a host that a rule matches, the first one counts, and sidera signs in with the certificate only: no key file, no agent. A host with an `ssh_key` of its own keeps it, as that is more specific. Jump hosts follow the same rules.

### What happens

1. The engine makes an Ed25519 key in memory, one for each rule and run.
2. It sends the **public** key to the plugin, with the name of the login user as the only principal, the time that it asks for, and a key ID: `sidera RUN_ID`, with the project and voyage in `sidera serve`.
3. The store signs it, and the engine checks the answer: it is a user certificate, for this key, for this principal, valid now, and for no longer than was asked.
4. It signs in with it. Before a new connection it asks for another one if less than a minute is left. A connection that is open stays open when its certificate ends, as `sshd` checks it at the sign-in only.
5. The key is gone with the process. A resumed run makes a new one.

The `sshd` of every host logs the key ID, so its log names the run.

### The plugin protocol

A new service beside `SecretSource`, which a plugin may have:

```proto
service CertificateSource {
  rpc Sign(SignRequest) returns (SignResponse);
}
message SignRequest  { string backend = 1; string location = 2; bytes public_key = 3;
                       repeated string principals = 4; int64 ttl_seconds = 5; string key_id = 6; string run_id = 7; }
message SignResponse { bytes certificate = 1; }
```

The private key never leaves the engine: the engine owns SSH, as before. The plugin `vault` implements it with the SSH secrets engine that OpenBao and Vault both have.

### On the hosts

`sshd` has to trust the CA of the store: `TrustedUserCAKeys` and its public key. A module of the library, `sshca`, puts it there, checks the configuration before it reloads `sshd`, and tries a sign-in with a certificate before the course ends. Taking the old keys away is a function of its own, never a part of the first.

## 3. The identity of a run

### A token that says who runs

`sidera serve` signs a token (JWT) for a run when the run asks for one, as the pipelines of GitHub and GitLab do:

| Claim | Example |
| --- | --- |
| `iss` | `https://sidera.example.org`, the `public_url` |
| `sub` | `project:shop:voyage:deploy:mode:apply` |
| `aud` | what the course or the configuration names, such as `openbao` |
| `project`, `voyage`, `course`, `mode` | `shop`, `deploy`, `main.star:main`, `apply` |
| `commit` | the approved commit that runs; missing for a project that is a directory |
| `asked_by`, `schedule` | who asked, or which schedule |
| `run`, `run_id`, `jti` | the run, and a number of its own for the token |
| `iat`, `nbf`, `exp` | five minutes, never more |

The store checks the signature with the public keys of sidera, at `/.well-known/openid-configuration` and the address it names. Its role says which claims it wants: the policy `shop-db` for `project` = `shop` and `voyage` = `deploy`, for example. Clouds accept such tokens too, so the plugins B-55 to B-59 can sign in without a key that lasts.

### In a project

A new backend of the engine, `identity`, whose location is the audience:

```yaml
plugins:
  vault:
    address: https://bao.example.org:8200
    jwt:
      role: shop
      token: identity:openbao
```

`jwt` is new in the plugin, beside `token` and `approle`. A course can use `secret("identity:AUDIENCE")` wherever a secret may go. The value is a secret like all others: masked, never written down.

### On the command line: SPIFFE

Without a server nobody can vouch for a run. A program that signs its own tokens on somebody's laptop proves nothing. There, `identity:` asks a SPIRE agent for a JWT-SVID through the Workload API:

```yaml
identity:
  spiffe: unix:///run/spire/agent/public/api.sock
```

SPIRE knows the process by its user and its binary, so the identity is that of the controller, not of the course. A pipeline of GitHub or GitLab has a token of its own already: `env:` or `file:` hands it to `jwt.token`.

`sidera serve` can use SPIRE as well, for what the server itself needs. This section does not change that a run in it gets the token of the server, as only that one names the voyage.

## 4. Why not as proposed before

§15 of the core specification would give each pair of program and host a SPIFFE identity, through SPIRE's Delegated Identity API, and hand it to the scripts on the hosts.

- With that API, whoever is a delegate can have the identity of any workload of the agent. The worker would be one, for a gain that a token with claims gives too.
- An entry in SPIRE for each program, changed with each commit, is work that nobody would keep up. A rule on claims is written once for a voyage.
- Software on a host gets its identity from SPIRE by itself, with the library's modules `spire` and `spire-lxd`. It needs nothing from sidera.
- A script that needs a token on a host gets it as every secret, on its standard input: `secret("identity:AUDIENCE")`.

So operations get no `wants_identity`, and §15 becomes a pointer to this file.

## 5. Keys of the server

- A key pair (ES256, which OpenBao, Vault and the clouds all accept) is made by the first worker that starts, and sealed in the database with the key that seals the runs (`state.key`). The pages read the public half only.
- **Only the worker signs, never the process of the run.** The run asks its worker over the pipe that they have already, and gives the audience. The worker takes all claims from the row of the run in the database.
- A new key every 90 days. The old public key stays published for a day, so that no token becomes invalid early. An administrator can have a new one made at once, which is in the audit log.
- Each token is in the audit log: run, audience, `jti`. Never the token.

## 6. Threat model

| Threat | Mitigation | What remains |
| --- | --- | --- |
| Somebody copies a key from the controller | There is none for the hosts, nor for the store | The CA in the store, which never leaves it, and the server's signing key, sealed in the database |
| A voyage reads secrets of another | The store gives them by the claims, which the worker takes from the database, not from the course | A role in the store with too wide a rule. The manual shows rules that name project and voyage |
| A course is changed to get more | Courses from Git run at approved commits only; the claim `commit` allows a stricter rule | Whoever approves a commit without reading it |
| A project that is a directory has no approval | It has no `commit` claim, so a rule can refuse it | |
| A simulation uses secrets of a real run | `mode` is a claim and a part of `sub` | |
| A token is stolen on its way | Five minutes, one audience, TLS only, masked in all output | Whoever has it within that time can use it at that one service |
| A service that gets a token uses it elsewhere | `aud` is mandatory and has no default | Two services that accept the same audience |
| The server is taken over | Its key signs for every voyage: protect the worker like a CA. Another key can be made at once, and the store has its own log | Until that is done, all that the roles allow |
| A plugin in the process of a run asks for tokens | Only plugins that the administrator allowed start; every token is in the audit log with its audience | A bad plugin has the identity of the runs that load it, as it has their secrets today |
| The store signs for more than was asked | The engine checks principal, key and times, and refuses the certificate | |
| A certificate is used after its run | Minutes; its key was in memory only | Memory of the worker's machine |
| The store is down | The run fails before it changes anything: certificates are asked for at the first connection, and the error names the store. No way back to an old key by itself | A way in for emergencies, which the manual asks for: a key kept offline |
| `sshca` locks everybody out | It tries the new way in before it ends, and never removes keys in the same step | |
| The clocks differ | `nbf` and the certificate begin a minute early | More than a minute apart: the error says so |

## 7. What changes for others

- The plugin protocol gets a service. Older plugins go on working, and a rule that names a backend without it is refused before the run starts.
- The plugin `vault` gets `jwt` and `Sign`, in a release of its own, after sidera's.
- New tables for the keys in `sidera serve`. The pages get the two addresses for the public keys, which need no sign-in.

## 8. Tests

- **Certificates:** a CA in the test, `sshd` in the containers of `make lab`: right, wrong principal, ended, not valid yet, another key, one for hosts; renewal in a long run; a jump host; a resumed run.
- **Tokens:** each claim against the row of the run; an audience that is missing; a run that tries to give claims; two keys at once during the change; fuzzing of what the process of a run sends to its worker.
- **For real:** OpenBao in a container, with a role that lets one voyage read and refuses another; SPIRE from the library's module for the command line; two workers.
- **`sshca`** on machines of all systems that the library supports, with a broken `sshd_config` among the cases.

## 9. Steps

1. Certificates in the engine and the protocol, `Sign` in the plugin `vault`, `sshca` in the library.
2. Tokens of `sidera serve`, `identity:`, and `jwt` in the plugin `vault`.
3. `identity:` through SPIFFE on the command line.

Each step is a release that is useful without the next.

## 10. Left out

- Certificates **of the hosts**. sidera accepts them already (`@cert-authority` in `known_hosts`).
- X.509-SVIDs, and `sidera serve` as a SPIFFE trust domain of its own.
- Revoking a certificate or a token: they end after minutes.
- A signer other than OpenBao or Vault. The protocol leaves room for one.

## 11. To decide

1. **The identity comes from the server, by claims**, and SPIFFE serves the command line (sections 3 and 4). §15 of the core specification is dropped.
2. **Certificates through a new service of the plugin protocol**; the private key stays in the engine (section 2).
3. **No way back:** a host with a certificate rule is never tried with another key (section 2), and the store has to answer.
4. **The order of section 9:** certificates first.

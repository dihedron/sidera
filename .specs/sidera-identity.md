# Identity of runs, and SSH certificates

Status: **approved**, 2026-12-31. Built: sections 1 and 2, and the command line, in 0.29.0; `sidera serve` in 0.30.0. Backlog B-3 and B-26. It answers the open question of `sidera-core-engine.md` §14 on workload identity, and replaces its §15.

## 1. Why

Today sidera needs keys that last:

- **To the hosts:** an SSH private key, in a file or in a store. Whoever copies it can sign in to every host until somebody notices and changes it everywhere.
- **To the store:** OpenBao or Vault gives its secrets for a token or the secret ID of an AppRole, which lie on the disk of the controller. With `sidera serve`, all voyages share them. A voyage that updates the web servers can read the password of the database.

After this:

- On the command line, sidera proves to the store that it runs for user X on controller Y, through SPIRE. Neither a token of the store nor an SSH key lies on the disk.
- sidera makes an SSH key in memory for each run, and the store signs a certificate for it that is good for minutes.
- In `sidera serve`, a run proves which voyage of which project it is, through SPIRE too. The store decides what this voyage may read.

All of it is opt-in. Without SPIRE, sidera and `sidera serve` work as before, with a token or an AppRole for the store and with key files for the hosts.

The command line comes first (section 8).

### Three ways to the hosts

One sign-in to the store serves all three. Only the policy of the store differs.

| | Certificate | Key in the store | Password in the store |
| --- | --- | --- | --- |
| In sidera | `ssh.certificates`, section 2 | `ssh_key = secret("vault:kv/deploy/ssh#private_key")`, there today | `password = secret("vault:kv/hosts/web-01#password")`, there today |
| What a host needs | The public key of the store's CA, once | The public key of the user, again after each change of the key | The password, and an `sshd` that allows passwords |
| What a host that was taken over learns | Nothing that it can use | Nothing that it can use | The password |
| Who copies it can use it | For minutes | Until the key is changed on all hosts | Until the password is changed |
| Meant for | Everything | Hosts whose `sshd` cannot be configured | The first contact with a new host, and `become_password` where `sudo` asks |

With a key or a password, the store controls who **reads** it, and no more: afterwards it works from any machine. The manual says so, recommends the certificate, and asks for one password per host.

## 2. SSH certificates

### In `sidera.yaml`

```yaml
ssh:
  certificates:
    - signer: vault:ssh/sign/deploy    # a backend of a plugin, and its path
      hosts: group:linux               # as --limit; all, if left out
      ttl: 15m
```

For a host that a rule matches, the first one counts, and sidera signs in with the certificate only: no key file, no agent. A host whose fleet names an `ssh_key` or a `password` keeps that, as it is more specific: so a new host is reached with its password until it trusts the CA. Jump hosts follow the same rules.

### What happens

1. The engine makes an Ed25519 key in memory, one for each rule and run.
2. It sends the **public** key to the plugin, with the name of the login user as the only principal, the time that it asks for, and a key ID: `sidera RUN_ID`, with the voyage in `sidera serve`.
3. The store signs it, and the engine checks the answer: it is a user certificate, for this key, for this principal, valid now, and for no longer than was asked.
4. It signs in with it. Before a new connection it asks for another one if less than a minute is left. A connection that is open stays open when its certificate ends, as `sshd` checks it at the sign-in only.
5. The key is gone with the process. A resumed run makes a new one.

The `sshd` of every host logs the key ID, so its log names the run. sidera only asks for this ID, and a user could ask for another. A role of the store that sets the ID itself (`key_id_format` with `{{token_display_name}}`) puts the proven identity in the log instead. The engine accepts both.

### The plugin protocol

A new service beside `SecretSource`, which a plugin may have:

```proto
service CertificateSource {
  rpc Sign(SignRequest) returns (SignResponse);
}
message SignRequest  { string backend = 1; string location = 2; string public_key = 3; // as in authorized_keys
                       string principal = 4; int64 ttl_seconds = 5; string key_id = 6; string run_id = 7; }
message SignResponse { string certificate = 1; } // as in FILE-cert.pub
```

As built, the key and the certificate are lines of text, as OpenSSH, OpenBao and Vault write them, and there is one principal, as sidera never asks for more. `sshd` lets a jump host forward only for a certificate with the extension `permit-port-forwarding`, which the role of the store has to give: the error says so.

The private key never leaves the engine: the engine owns SSH, as before. The plugin `vault` implements it with the SSH secrets engine that OpenBao and Vault both have.

### On the hosts

`sshd` has to trust the CA of the store: `TrustedUserCAKeys` and its public key. A module of the library, `sshca`, puts it there, checks the configuration before it reloads `sshd`, and tries a sign-in with a certificate before the course ends. Taking the old keys away, and turning passwords off, are functions of their own, never a part of the first.

## 3. The identity

A new backend of the engine, `identity`, gives a token (JWT) that says who runs. Its location is the audience, the one service that may accept the token:

```yaml
identity:
  spiffe: unix:///run/spire/agent/public/api.sock   # the command line only
plugins:
  vault:
    address: https://bao.example.org:8200
    jwt:
      role: deploy
      token: identity:openbao
```

`jwt` is new in the plugin, beside `token` and `approle`. A course can use `secret("identity:AUDIENCE")` wherever a secret may go. The value is a secret like all others: masked, never written down. It is not kept for the run as other secrets are, but asked for again when it has ended.

If SPIRE gives the process several identities, sidera refuses to guess: `identity.id` names the one to ask for.

The token is good for minutes and a run may take hours, so the plugin renews the token that the store gave it for as long as the run lasts, and revokes it at the end. The role in the store sets the limit (`token_max_ttl`).

### On the command line: user X, controller Y, program sidera

1. The SPIRE agent on Y has proven to the SPIRE server which machine it is: by a certificate, by LXD, or by a TPM.
2. The engine asks the agent for a JWT-SVID through the Workload API, on a local socket. The engine does it itself: a plugin is another program, with another path.
3. The agent asks the kernel who is calling. An entry in SPIRE, for the agent of Y only, wants `unix:user:X` and `unix:path:/usr/bin/sidera`, and gives the identity `spiffe://example.org/controller/Y/X`.
4. The plugin signs in to the store with the token. The role there accepts this subject (`bound_subject`) and this audience only, and its policy allows one path, such as `ssh/sign/deploy`.
5. The signing role limits the accounts and the time. It can also tie the certificate to the address of Y (`source-address`), with one role for each controller. A host behind a jump host sees the address of the jump host, so that one has to be in the role.

The store has to know the public keys of SPIRE, which change by themselves. The module `spire` of the library therefore learns to install SPIRE's OIDC discovery provider, and the store reads the keys there. It runs on the host of an agent and gets the keys from it: on the server's host it would use the socket that can issue any identity.

The path is enough, without a hash of the program, if only root can write to it: a package puts sidera in `/usr/bin`. A hash would change with each release.

A pipeline of GitHub or GitLab has a token of its own already: `env:` or `file:` hands it to `jwt.token`.

### What this proves, and two ways to set it up

User and machine are proven strictly, up to root on Y, who can be every user there. The program is not: X can stop sidera in a debugger, or name a false store in `sidera.yaml` and receive the token. X cannot ask as another user or from another machine, but can use what was obtained until it ends. Nor does it say which course runs.

- **Simple:** X runs sidera with their own account. Right where X is trusted to work on these hosts anyway, and the aim is that no key lies around and that nobody else gets in.
- **Strict:** sidera runs with an account of its own, such as `sidera-ops`, which nobody signs in to. SPIRE knows that account. `sudo` lets X start one program of root's as `sidera-ops`; it knows the project and the courses that X may name, and takes nothing else from X. Project, configuration and plugins belong to root. X can then neither debug the process nor change where the token goes, and the log of `sudo` names X. The identity names the account and not X.

The manual has both, with the entries of SPIRE, the roles of the store and the rule of `sudo`. Whoever wants approvals too takes `sidera serve`.

### In `sidera serve`: the voyage

On a server all voyages run as the same user, on the same machine, with the same program. For SPIRE they are one workload. `sidera serve` is a runtime, as Kubernetes or a container engine is, and is treated as SPIRE treats those: a **workload attestor**, a plugin of the SPIRE agent, asks the runtime what a process is.

1. Each run is a process of its own, which its worker started. It asks the agent for a token, with the code that the command line uses.
2. The agent gives the process ID to the attestor `sidera`. The attestor asks the worker, on a local socket, which run that process is.
3. The worker takes the answer from its database and from the processes that it started, never from the course. For any other process it answers that it is none of its own, and the attestor then gives no selectors.
4. An entry in SPIRE turns selectors into an identity.

| Selector | Example |
| --- | --- |
| `sidera:project` | `sidera:project:shop` |
| `sidera:voyage` | `sidera:voyage:shop/deploy`, as two projects may have a voyage of the same name |
| `sidera:mode` | `sidera:mode:apply`, or `simulate` |
| `sidera:approved` | `sidera:approved:true` for a project from Git at an approved commit; `false` for a directory |
| `sidera:trigger` | `sidera:trigger:person`, `schedule` or `program` |
| `sidera:group` | `sidera:group:directory/ops`, one for each group of who asked, after the name of its provider, as an administrator of sidera can make a local group with the name of one of the directory; none for a schedule. A run that somebody else resumed has the groups that both are in |

By default an identity stands for a voyage and a mode: `spiffe://example.org/sidera/shop/deploy/apply`. A group goes into an entry only where it should change what a voyage may read: a scheduled run has no person, and somebody in two groups would get two identities, which sidera refuses.

```yaml
# in the configuration of the server: opt-in
identity:
  spiffe: unix:///run/spire/agent/public/api.sock
  attest: /run/sidera/attest.sock      # where the attestor asks the worker
```

- Without `identity`, the worker opens no socket, and `identity:` in a run is refused with a message that says so. `identity.spiffe` in the file of a project does not count in a server: the administrator decides.
- The attestor is sidera's own binary, started by the agent as `sidera serve --attest SOCKET`, so that nothing else has to be installed. The module `spire` configures it on request.
- Only root can connect to the worker's socket: the SPIRE agent runs as root.
- With several workers, each machine has an agent, and the entries hold on all of them.
- The voyages of a project share its `sidera.yaml`, and so the role in the store. The role therefore accepts all identities of the project and has no policy. In OpenBao and Vault, an entity for each voyage has the policies, with the SPIFFE ID as its alias.

**The entries.** SPIRE needs one for each voyage and mode that wants an identity. `sidera serve` does not write them: whoever may write entries can give any identity of the trust domain, to anybody. The page of a voyage shows the entry that it needs, as YAML for the file that the module `spire` applies, and people review that file as all others.

## 4. What was considered

**Tokens that `sidera serve` signs itself**, as GitHub and GitLab do, with the voyage, the commit and the person as claims. It needs no SPIRE. But the server would have a key that can pose as every voyage, from anywhere once it is stolen, which has to be kept, sealed and replaced; and the store would have to trust two signers. It can come later for servers without SPIRE.

**A plugin of the SPIRE server**, such as a node attestor. Those prove machines. It would fit voyages that run in a virtual machine of their own, each with an agent.

**An identity for each pair of program and host**, as §15 of the core specification proposed, through SPIRE's Delegated Identity API, handed to the scripts on the hosts. Whoever is a delegate can have the identity of any workload of the agent. Software on a host gets its identity from SPIRE by itself, and a script that needs a token gets it as every secret, on its standard input: `secret("identity:AUDIENCE")`. So operations get no `wants_identity`, and §15 becomes a pointer to this file.

## 5. Threat model

| Threat | Mitigation | What remains |
| --- | --- | --- |
| Somebody copies a key from the controller | There is none for the hosts, nor for the store | The CA in the store, which never leaves it |
| Another user or another machine asks for a certificate | SPIRE gives them another identity or none, and the role accepts one subject | Root on the controller, and whoever controls the SPIRE server |
| X uses the token without sidera | The strict way of section 3 | The simple way does not stop it. It stays X on Y who gets the token |
| X runs a course that nobody has read | The strict way: a list of courses that belong to root; or `sidera serve` | The simple way does not stop it |
| Another program is put in place of sidera | `unix:path` of a file that only root can write | A path that X can write to: the manual warns |
| A certificate and its key are taken from memory | Minutes, and `source-address` where the role has it | Use from Y itself in that time |
| A key or password read from the store is copied | The store logs who read it | It works until it is changed: use a certificate |
| A host that was taken over collects a password | One password per host | The password of that host |
| SPIRE or its discovery provider is down | The run fails before it changes anything, and the error names the socket or the store | As for the store below |
| A voyage reads secrets of another | The store gives them by the identity, which comes from what the worker says of the process, not from the course | An entry with too wide selectors. The page of the voyage shows the right one |
| A course is changed to get more | Courses from Git run at approved commits only, and an entry can want `sidera:approved:true` | Whoever approves a commit without reading it |
| A simulation uses secrets of a real run | `sidera:mode` | An entry without it |
| A run takes the identity of another | The kernel names the process that asks; the worker knows which it started, and the agent notices a process ID that was used again | Runs of one worker have the same user, which is also the worker's. A plugin that attacks the process of another run can use its identity, as it can read its memory today, and one that takes the place of the worker's socket can pass for each voyage with an entry on that machine. Voyages that must not trust each other belong on different workers |
| Somebody else asks the worker which run a process is | The socket is for root only, and the answer holds names, no secret | |
| A token is stolen on its way | Five minutes, one audience, TLS only, masked in all output | Whoever has it within that time can use it at that one service |
| A service that gets a token uses it elsewhere | `aud` is mandatory and has no default | Two services that accept the same audience |
| The server is taken over | It has no signing key, and can have only the identities of the voyages with an entry on that machine; SPIRE can ban its agent | Until then, all that those voyages may do |
| Whoever may write entries gives themselves an identity | `sidera serve` has no right to; the file of entries is reviewed | The SPIRE server, which is to be guarded as a CA |
| The store signs for more than was asked | The engine checks principal, key and times, and refuses the certificate | |
| A certificate is used after its run | Minutes; its key was in memory only | Memory of the worker's machine |
| The store is down | The run fails before it changes anything: certificates are asked for at the first connection, and the error names the store. No way back to an old key by itself | A way in for emergencies, which the manual asks for: a key kept offline |
| `sshca` locks everybody out | It tries the new way in before it ends, and never removes keys in the same step | |
| The clocks differ | `nbf` and the certificate begin a minute early | More than a minute apart: the error says so |

## 6. What changes for others

- The plugin protocol gets a service. Older plugins go on working, and a rule that names a backend without it is refused before the run starts.
- The plugin `vault` gets `jwt` and `Sign`, in a release of its own, after sidera's.
- The library gets the discovery provider in `spire`, and the module `sshca`.
- `identity` is a new section of `sidera.yaml`. The engine uses `go-spiffe`, the library of the SPIFFE project, for the Workload API.
- The configuration of `sidera serve` gets `identity`, and the page of a voyage its entry. The database does not change.

## 7. Tests

- **Certificates:** a CA in the test, `sshd` in the containers of `make lab`: right, wrong principal, ended, not valid yet, another key, one for hosts; renewal in a long run; a jump host; a resumed run.
- **The command line, for real:** SPIRE and OpenBao on lab machines, with two controllers. X on Y gets in. Refused are another user on Y, X on another controller, another program of X on Y, another audience, and a certificate used from another address. Also a run that is longer than the token, new keys in SPIRE during a run, and the strict way with `sudo`: X tries a course that is not on the list, another configuration, and a debugger.
- **The three ways:** the same course with a certificate, a key from the store and a password from the store, with the same sign-in.
- **The attestor:** each selector against the row of the run; a process that is no run, a child of a run, one that has ended; a socket that is asked by another user; fuzzing of what the attestor and the worker send each other; a server without `identity`.
- **The server, for real:** OpenBao in a container, with a role that lets one voyage read and refuses another, and a simulation; SPIRE with the attestor; two workers.
- **`sshca`** on machines of all systems that the library supports, with a broken `sshd_config` among the cases.

## 8. Steps

1. **Sign-in from the command line:** `identity:` through SPIFFE in the engine, `jwt` in the plugin `vault`, the discovery provider in the module `spire`. The key and the password in the store then work without a token on the disk.
2. **Certificates:** `ssh.certificates` and the protocol, `Sign` in the plugin `vault`, the module `sshca`.
3. **`sidera serve`:** the attestor, the worker's socket, the entry on the page of a voyage, and the attestor in the module `spire`.

Each step is a release that is useful without the next.

## 9. Left out

- Certificates **of the hosts**. sidera accepts them already (`@cert-authority` in `known_hosts`).
- X.509-SVIDs, and `sidera serve` as a SPIFFE trust domain of its own.
- Revoking a certificate or a token: they end after minutes.
- Signing with a key that never leaves the store (the `transit` engine): each new connection would need the store, for little more than a certificate gives.
- Changing keys and passwords in the store: the plugin only reads there.
- SPIFFE on a controller with Windows.
- A signer other than OpenBao or Vault. The protocol leaves room for one.

## 10. Decided

On 2026-12-31:

1. **The command line first,** in the order of section 8: the sign-in, then certificates, then `sidera serve`.
2. **Both ways to set it up** (section 3): the simple one with X's own account, the strict one with an account of its own. The first is no wall against X, and the manual says so.
3. **The certificate is the main way to the hosts.** A key in the store is the second, a password for the first contact and for `sudo` (section 1).
4. **Certificates through a new service of the plugin protocol**; the private key stays in the engine (section 2).
5. **No way back:** a host with a certificate rule is never tried with another key, and the store has to answer (section 2).
6. **In `sidera serve` SPIRE vouches for the voyage,** through a workload attestor that asks the worker; sidera signs nothing itself. All of SPIRE is opt-in.

# Signing in to `sidera serve` with LDAP, OpenID Connect and SAML

Status: **built** (approved 2026-12-28), but for a run in a lab of virtual machines: section 11. Backlog B-46. Completes section 4.6 of [sidera-serve.md](sidera-serve.md).

## 1. Purpose

People sign in to the management system with the account that their organisation gives them, and their groups come with them. Today there are local users only.

A provider answers one question: who is this, and in which groups. What they may do stays with sidera: roles are granted to users and groups in its pages.

Not here: tokens for the API and programs that sign in (B-3), creating users ahead with SCIM, and signing in to the command line, which has no server.

## 2. Decisions

| Decision | Choice | Why |
| --- | --- | --- |
| Where providers are configured | `serve.yaml`, not the pages | Whoever takes over the web process or an administrator's session cannot add a way in |
| Who may sign in | People in one of the groups that `allow` names | An organisation's directory has everybody in it. Without `allow` the server does not start |
| A person seen for the first time | Gets a user without any role, shown to administrators | A role comes from a grant, to them or to their group |
| The user | Provider and stable subject; the name is only shown | A name can be given to somebody else later |
| Two providers with the same person | Two users | To join them by e-mail address would let one provider take over accounts of the other |
| Groups | Read at each sign-in, replaced as a whole; those that have a grant or are in `allow` are kept, the others are not stored | An organisation has thousands |
| How soon a person who left is out | LDAP: asked again every 5 minutes of use. OpenID Connect: the refresh token every 5 minutes, and back-channel logout. SAML: at the end of the session, which is therefore 1 hour at most | SAML has no way to ask again without the browser |
| Emergency | One local user keeps working, with `local: emergency`; its use is written to the audit log as such and shown on the pages of administrators | The provider can be down |
| Libraries | `go-ldap/ldap/v3`, `coreos/go-oidc/v3` with `golang.org/x/oauth2`, `crewjam/saml` | The first two as in veho. For the third see section 6 |

veho's code for LDAP and OpenID Connect is the start (`internal/ldapauth`, `internal/ui/login.go`, `internal/testidp`); its copyright has the same holder.

## 3. Configuration

```yaml
sign_in:
  local: emergency            # or yes (default), or no
  emergency_user: breakglass
  providers:
    - name: corp              # in the identity of its users: do not change it later
      title: Example account  # on the button
      ldap:
        url: ldaps://ldap.example.org
        ca: /etc/sidera/web/ldap-ca.crt
        bind_dn: cn=sidera,ou=services,dc=example,dc=org
        bind_password: file:/etc/sidera/web/ldap.pw
        users: ou=people,dc=example,dc=org
        user_filter: (uid={username})
        id: entryUUID         # objectGUID for Active Directory
        groups: ou=groups,dc=example,dc=org
        nested: false
      allow: [sidera-users]
    - name: sso
      title: Single sign-on
      oidc:
        issuer: https://id.example.org/realms/main
        client_id: sidera
        client_secret: file:/etc/sidera/web/oidc.pw
        groups: groups        # the claim
      allow: [/sidera]
    - name: partner
      title: Partner
      saml:
        metadata: /etc/sidera/web/partner.xml   # a file: it holds the keys that are trusted
        subject: urn:oid:0.9.2342.19200300.100.1.1
        groups: groups
      allow: [operators]
```

The file is strict, as today. `ldap://` is refused without StartTLS, `http://` for an issuer unless it is loopback, and there is no way to turn the check of certificates off. Only the web role reads the section.

## 4. The interface

LDAP takes a name and a password through a form of ours (`Password`), OpenID Connect sends the browser away and gets it back (`Browser`, with `Begin` and `Finish` as in section 4.6 of `sidera-serve.md`, and `Ended` for back-channel logout). What both have (`internal/serve/signin`):

```go
// Again asks whether the person of a session is still welcome, and in which
// groups. ErrDenied ends the session; any other error leaves it as it is, for a
// limited time.
Again(ctx context.Context, state []byte) (store.Identity, []byte, error)
```

`state` is what the provider needs for that: the name for LDAP, the refresh token for OpenID Connect. It is kept with the session, sealed with a key that is derived from the session's cookie, which the database does not have. A copy of the database therefore gives no token. SAML returns `ErrDenied` after its hour.

A provider that does not answer does not end the sessions of people at work: they last 30 minutes more, and then ask to sign in.

Tables: `sessions` gets `state`, `asked_at`, `answered_at`, `sid` (for back-channel logout), and `users` gets `last_seen_at`. The provider of a session is that of its user. A group of a provider is stored when `allow` or an administrator names it, and only such groups are read from what the provider says. Local groups may have members of any provider; groups of a provider get their members only from it.

## 5. The three ways

**LDAP.** The form of today, with a choice of provider when there is more than one. The server searches for the person with its service account, then binds as them. No entry and two entries are both refusals, after the same work. An empty password is refused before it is sent, as LDAP takes it for an anonymous bind and says yes. The delays that grow with failures count here too, which also keeps the directory from locking an account.

**OpenID Connect.** Authorization code with PKCE. `state`, `nonce` and the verifier travel in a cookie of ten minutes, sealed with a key from the client's secret, which all web servers have, with nothing in the database before the sign-in succeeds. Each provider has its own callback, `/login/NAME/callback`, and `iss` is checked when it comes, so that one provider cannot answer for another. The ID token is checked for issuer, audience, `nonce`, age and an asymmetric algorithm. If a claim of groups is missing, the sign-in is refused with a message in the log, and a session whose user is asked for again ends: Keycloak 26 leaves the claim out for a person who is in no group, so taking it for a fault of the provider would keep somebody who has left their last group signed in for the grace period (found with a real Keycloak on 2026-12-29).

**SAML.** The server asks, the provider answers with a form sent by `POST`; an answer that nobody asked for is refused. The assertion itself must be signed, with a key from the metadata file and SHA-256 or better; an answer with more than one assertion is refused. Audience, recipient, time and `InResponseTo` are checked, and each assertion counts once: its ID is kept in the database until it expires, for all web servers together.

After every sign-in the browser goes to a path of this server only.

## 6. SAML: is it worth it

SAML signs XML, and nearly every library for it has had a fault that let somebody in as another person. For `crewjam/saml` the Go vulnerability database has five entries, the last fixed in 0.5.2; the current version is 0.6.5 of 2026-12-23. The library beneath it, `goxmldsig`, had two in 2026, fixed in 1.6.0 and 1.6.1. The alternative `gosaml2` has eight entries. Two ways:

| | In sidera | Through Keycloak or another broker |
| --- | --- | --- |
| Work for us | A provider, its tests and its upkeep | None: a chapter of the manual |
| Work for who installs | A metadata file | A Keycloak, which the module `iam` of the library installs |
| A new fault in a SAML library | A release of ours, in a hurry | Not ours |

**Proposal: LDAP and OpenID Connect now; SAML through a broker, with the chapter and a test of it in the lab; SAML in sidera when somebody cannot run a broker.** The interface has its place already, and section 5 its rules.

## 7. Threat model

| Threat | Mitigation | What remains |
| --- | --- | --- |
| A provider says that somebody is an administrator | It gives only a name and groups; roles are granted here, each grant in the audit log | Whoever administers the provider can put themselves in a group that has a role: that is what trusting it means |
| Two people with one name, or a name given again | The subject identifies, not the name; the pages show the provider beside the name | A provider that gives a subject twice |
| An identity of one provider is taken for another's | The provider is in every key; a callback for each; `iss` | |
| Forged sign-in, stolen code, replay | `state`, `nonce`, PKCE, short lives; for SAML also `InResponseTo` and single use | |
| Injection into the LDAP filter | The name is escaped and its form checked first | |
| Passwords pass through sidera with LDAP | TLS always; never stored nor logged. The manual recommends OpenID Connect, where sidera never sees one | The web process, if it is taken over, sees those that are typed |
| The database leaks | State of sessions is sealed with a key it does not have | |
| Passwords are guessed, or accounts of others are locked | Delays for each name and address | A slow attack from many addresses |
| The emergency user is a back door | One, named in the file; a long random password that `--first-user` makes; every use in the audit log and in syslog | A password that is kept badly |
| Somebody left the organisation | Section 2: 5 minutes with LDAP and OpenID Connect. A run they started goes on, as when a local user is disabled | An hour with SAML |
| The provider is down, or slow | Limits of time; the sessions of people at work go on for 30 minutes; the emergency user | Nobody else can sign in |

## 8. Tests

- Unit: for LDAP a small server in the test, for OpenID Connect veho's `testidp`. Every refusal of section 5 has a case, and so has a person who loses a group between two requests.
- Fuzz: the claims, the form of names, and the LDAP filter.
- Lab: the module `iam` (OpenLDAP and Keycloak) with `sidera serve`, two web servers behind the balancer of the soak's lab: sign in with both ways; take a person out of a group and measure how long they stay; stop Keycloak; the emergency user. With the broker, a second realm plays the SAML provider.

## 9. Steps

| Step | Content |
| --- | --- |
| 1 | The configuration, `allow`, users and groups of providers, the emergency user; the pages that show them |
| 2 | LDAP |
| 3 | OpenID Connect, back-channel logout |
| 4 | The lab, the manual, SAML through a broker |

## 10. Decided with the approval

1. SAML goes through a broker for now (section 6), and not in sidera.
2. Providers in the file and not in the pages.
3. `allow` is required, and a new person has no role until somebody grants one.
4. The emergency user replaces "local users can be turned off, but for one account": `local: no` exists too, for who prefers no back door.

## 11. What was tried

`test/lab/signin/keycloak.sh test` starts Keycloak 26.8.4 in a container and signs in to two web servers that take turns, as behind a load balancer without sticky sessions. On 2026-12-29:

| What | Outcome |
| --- | --- |
| Somebody in none of the groups of `allow` | Refused. Keycloak sends no claim for who is in no group (section 5) |
| Sign-in, and two refreshes of the token | Works, on either web server |
| Signed out at the provider, with two browsers | Both sessions end at once |
| Out of the group of `allow`; out of the last group; disabled | Signed out at the next question, five minutes later at most |
| Through the broker, from a realm that plays the provider of SAML | Works; the groups come from an attribute |
| Out of the group at the provider of SAML | **Stays signed in** until the next sign-in, or the end of the session at the broker: the manual says to make that an hour at most |

LDAP was tried by hand with OpenLDAP, over `ldaps` and StartTLS.

Not tried: Active Directory; other providers of OpenID Connect; and all of it on the virtual machines of the soak's lab, with HAProxy, a Keycloak that stops while people work, and the emergency user. Unit tests cover the last two.

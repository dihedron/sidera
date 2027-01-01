<p align="center"><img src="assets/logo/sidera.svg" width="128" height="128" alt="sidera: a white four-pointed star with an S cut out of it, in a starry sky"></p>

# sidera

Agentless automation over SSH, scripted in Starlark.

Sidera runs programs written in a deterministic, always-terminating Starlark dialect on a controller and acts on hosts through plugins: over SSH with nothing but a POSIX `sh` on the target, or against remote APIs. It is a command, a Go library, and, as a preview, a web application. Loops, fan-out across hosts, batching, failure policies and the data passed between tasks are ordinary, visible constructs in the program, not conventions hidden in YAML.

The design is in [`.specs/sidera-core-engine.md`](.specs/sidera-core-engine.md). [sidera-module-library](https://github.com/dihedron/sidera-module-library) holds complete modules: among them the CIS hardening of Ubuntu 24.04 and of Rocky Linux 9, with their scores.

## Usage

### A course

```python
# main.star
load("@op//file", "file")
load("@op//pkg", "pkg")
load("@op//service", "service")

def main(ctx):
    def web(h):
        pkg.package(h, name = "nginx", _become = True)
        conf = file.copy(h, src = "nginx.conf", dest = "/etc/nginx/nginx.conf", _become = True)
        service.service(h, name = "nginx", state = "started", enabled = True, _become = True)
        if conf.changed:
            service.reload(h, name = "nginx", _become = True)
    parallel(ctx.fleet.group("web"), web)
```

A second run changes nothing. `sidera operation list` names every operation.

### Reaching hosts

Sidera logs in with the keys in `~/.ssh` or the ssh-agent, as the user named in the fleet, in `sidera.yaml` or, failing both, the one who runs it. A host must be in `known_hosts`, unless `host_key` gives its keys: a course that makes a machine can read them through the hypervisor (with the LXD plugin, `lxd.file_get` of `/etc/ssh/ssh_host_ed25519_key.pub`) and pass them to `host()`; then only those keys are accepted. Nothing is needed on it but `sshd`, a POSIX `sh` and, to become another user, `sudo` or `doas`.

```python
# fleet.star
group("dmz", jump = "bastion", become_password = secret("env:SUDO_PASSWORD"))
host("bastion", address = "203.0.113.7", user = "ops")
host("web-01", address = "10.0.1.11", user = "deploy", become = "sudo", groups = ["dmz"])
```

```yaml
# sidera.yaml (optional)
forks: 20
ssh:
  identities: [~/.ssh/deploy]
```

### Commands

```bash
sidera version        # one line
sidera version -v     # the build in detail
sidera version -u     # ask GitHub whether a newer release exists

sidera course apply main.star -p env=prod       # run main(ctx) of main.star; main.star:deploy runs deploy(ctx)
sidera course apply main.star --limit 'group:web' # narrow every selection the course makes
sidera course apply main.star --accept-new-hostkeys # record the SSH keys of hosts not in known_hosts
sidera course apply main.star -o plain           # one line per event; human is the default on a terminal, json is for machines
sidera course apply main.star --detailed-exitcode  # exit 2 when the run changed something
sidera course simulate main.star -p env=prod    # check mode: what apply would change, changing nothing
sidera course preflight main.star                  # check it without running it: loads, operation calls, futures, src files
sidera course test [PATH...] [--run REGEX] [-v]    # run the test_ functions of *_test.star against mocked operations
sidera fleet show [HOST]                # hosts, groups and merged variables, with their origin
sidera fleet show -f plugin:NAME        # the hosts a fleet plugin finds; course apply takes it too

sidera config show                          # settings of sidera.yaml in force, with their origin

sidera module lock [--update [REPO...]] [--prune]  # pin in sidera.lock the @git// modules the project loads
sidera module vendor [--prune]              # copy the pinned modules into vendor/modules, for offline runs
sidera module list                          # pinned modules, and whether their files are here and match
sidera course apply main.star --offline     # fetch no module from Git: vendored copies and the cache only

sidera plugin install NAME@VERSION FILE     # install a plugin's binary and pin it in sidera.lock
sidera plugin lock [NAME@VERSION...]        # pin installed plugins for this platform
sidera plugin list                          # pinned plugins, and whether they can start
sidera operation list                       # operations of the project's plugins
sidera operation show cmd.run               # arguments and output of an operation

sidera logbook list                 # runs recorded in .sidera/runs, newest first
sidera logbook show RUN_ID          # a run's events, as it printed them (-o json for JSON Lines)
sidera logbook diff RUN_A RUN_B     # operations whose outcome differs between two runs

sidera completion bash             # also zsh, fish, powershell
```

## Status

Version 0.30.1, a preview, for trying sidera out and commenting on it. Until 1.0.0, the language, the plugin protocol and the configuration may change between releases. The [plan](.specs/sidera-plan.md) says what comes next. The [changelog](#changelog) is at the end of this page.

Known limits:

- `sidera serve` has no sign-in through SAML itself, only through OpenID Connect, LDAP and a broker such as Keycloak. Its API is for programs only, with tokens that end after a year at most; it does not give what a course returned, cannot approve commits or administer, and has no webhooks ([spec](.specs/sidera-serve-api.md)). Signing in was tried with OpenLDAP and Keycloak, not with Active Directory ([what was tried](.specs/sidera-sign-in.md)). Its production mode ran for eight hours, three times, with a replicated PostgreSQL, a load balancer and three workers, the last time with programs, schedules and notices, under 113 faults: every run ended, or waited for a person, no recorded step was done twice, and no scheduled time was run twice ([what was seen](.specs/sidera-serve-soak.md)). It has not been tried for longer, or with many people at once, and runs that wait for an approval were not part of it. Notices go to e-mail, Slack and what is like it, webhooks and the channels of plugins; the plugins for Microsoft Teams and Telegram are not released yet (B-65 of the [backlog](.specs/sidera-backlog.md)). A secret in the answer of a service, under a name that says nothing of it, is shown with the requests of a run until the plugin names the field. The events of one run have no limit, and who only watches a run is signed out after 30 minutes.
- `sidera lsp` shows no mistake that only running the top level of a module finds, such as a wrong default of a parameter: `course preflight` does. The [extension for VS Code](https://github.com/dihedron/sidera-vscode) is not in the marketplace yet.
- `host_key` can be set in `fleet.star` and at run time, not in YAML or INI fleets.
- A module from Git that calls `local.write` writes into the project that loads it, as any module does.
- In a simulation, `if`, `len()` or a loop on an Unknown stops the run at the next operation call, because Starlark cannot fail them where they happen; comparing an Unknown with a known value gives `False` silently. Test with `is_known()` first.
- `re` has no backreferences or lookaround (RE2), and `re.sub` takes no function. A style applies to a whole message.
- SSH has a post-quantum key exchange with hosts that offer `mlkem768x25519-sha256` (OpenSSH 9.9 and newer; Enterprise Linux 9 turns it off). OpenSSH 8.5 to 9.8 has only `sntrup761x25519-sha512`, which Go's SSH library lacks, so those hosts get a classical one.
- Runs of `sidera serve` can have an identity on Linux only, with SPIRE. All runs of a worker have the same user, so a plugin that attacks the worker can pass for another voyage: voyages that must not trust each other need workers of their own.
- `ssh.certificates` needs a plugin that signs, such as sidera-vault-plugin 0.5.0.
- `vault:` and `sops:` references need their plugins, [sidera-vault-plugin](https://github.com/dihedron/sidera-vault-plugin) and [sidera-sops-plugin](https://github.com/dihedron/sidera-sops-plugin) (0.5.0 and 0.4.0).
- Plugins come as packages for Linux from their own releases, starting with `lxd` 0.10.0; there is no repository for apt, dnf or apk, and `plugin install` takes no URL (B-38).
- The operations of `disk` are for Linux, with ext4, xfs, swap and LVM. There is no RAID, no encryption, and nothing that removes or shrinks (B-72). A disk with anything on it has to be cleared by hand.
- On Alpine, changing an existing user needs the `shadow` package.
- Targets are tested on Debian, Ubuntu (24.04 and 26.04), AlmaLinux and Rocky Linux (9 and 10), Alpine, openSUSE and Arch Linux, and on FreeBSD, OpenBSD and NetBSD (amd64). NetBSD cannot take a user out of a group. On those three, `state = "latest"` has not been tested on an outdated package.
- As root, file operations refuse directories that another account can change, such as a home directory: use `_become = "user"` there.

## Verify a release

From 0.0.1 on, [releases](https://github.com/dihedron/sidera/releases) come with `checksums.txt`, which covers every file, and its signature. Download both next to the file you want, then:

```bash
curl -fsSLO https://raw.githubusercontent.com/dihedron/sidera/main/packaging/signing-key.asc
gpg --import signing-key.asc
gpg --verify checksums.txt.asc checksums.txt      # "Good signature from sidereal packaging" (the key's first name)
sha256sum --check --ignore-missing checksums.txt  # "OK" for your file
```

The `.deb` and `.rpm` packages are also signed themselves, with the same key; `rpm --import signing-key.asc` lets `rpm` check them. The `.apk` packages are covered by the checksums only. [RELEASING.md](RELEASING.md) says how a release is made.

### Plugins

Plugins are released on their own, signed in the same way with keys of their own. The first is [sidera-lxd-plugin](https://github.com/dihedron/sidera-lxd-plugin), which manages LXD. Download its archive for your platform from its releases, check it as above with the plugin's `signing-key.asc`, then, in the project:

```bash
tar xzf sidera-lxd-plugin_0.8.0_Linux_x86_64.tar.gz sidera-lxd
sidera plugin install lxd@0.8.0 ./sidera-lxd   # copies the binary and pins it in sidera.lock
```

Courses then `load("@op//lxd", "lxd")`.

## Build

```bash
make          # lint, then build for the current platform into dist/
make test     # tests with coverage
make lab      # run against real SSH targets in containers (needs docker)
make lab-vms  # the same on virtual machines (needs LXD, see .specs/sidera-lab.md)
make help     # every target
```

Building needs Go (the version in `go.mod`), [GoReleaser](https://goreleaser.com) v2 and golangci-lint v2.14.

## License

AGPL-3.0-only; see [LICENSE](LICENSE). Copyright (C) 2026 Andrea Funtò. Whoever distributes a changed sidera, or a program that links its packages, or lets others use a changed one over a network, gives them its source under the same license.

The courses, modules and fleets you write are yours, under the license you choose: sidera reads them as data.

## Changelog

### 0.30.1

- **The address of a private download stays private.** GitHub and other stores send a download on to an address that is signed: for some minutes, whoever has it can fetch the file. The events, the logbook, the pages of `sidera serve` and the error of a failed download showed the signature, and it is masked now.

Before upgrading:

- End or resume the interrupted runs first: a run resumes only with the version of sidera that started it.
- The logbooks of earlier runs stay as they are. The signatures in them have ended.

### 0.30.0

- **An identity for each voyage** ([spec](.specs/sidera-identity.md)): in `sidera serve`, a run can prove with SPIRE which voyage of which project it is, and whether it applies or simulates. A store of secrets then decides what this voyage may read, and no token for all of them lies on the worker. It is off until `identity.spiffe` in the configuration of the server names an agent.
- **sidera as a workload attestor**: the SPIRE agent starts `sidera serve --attest SOCKET`, which asks the worker which run a process is. The selectors are the project, the voyage, the mode, whether its commits are approved, what asked for it, and the groups of who did.
- **The page of a voyage shows its SPIRE entries** to whoever may change it.
- **The key ID of an SSH certificate** names the project of a voyage too, so the log of a host does.

Before upgrading:

- End or resume the interrupted runs first: a run resumes only with the version of sidera that started it.
- `identity:` in a project of `sidera serve` needs the agent in the configuration of the server. `identity.spiffe` of the project still does not count there.

### 0.29.0

- **Who runs sidera, without a stored secret** ([spec](.specs/sidera-identity.md)): with `identity.spiffe` in `sidera.yaml`, sidera asks the SPIFFE agent of the machine, such as that of SPIRE, for a token that names the user, the controller and the program. `secret("identity:openbao")` is that token, made for the one service that the word after the colon names, and it ends after minutes. A plugin's own settings take it too, so a store of secrets can let sidera in without a token on the disk.
- **SSH certificates**: with `ssh.certificates` in `sidera.yaml`, sidera makes an SSH key in memory for each run, and a store such as OpenBao or Vault signs it for some minutes, for the hosts of a rule. The hosts trust the store's authority, no key that opens them lies on the controller, and their logs name the run.
- Both are used only where `sidera.yaml` asks for them. Key files, the agent, passwords and the `ssh_key` of a host work as before.
- **For plugins:** a plugin can sign SSH certificates (`Plugin.Certificates`, `certificate_backends` in the manifest), and `sdktest.CertificateSource` tests it.

Before upgrading:

- End or resume the interrupted runs first: a run resumes only with the version of sidera that started it.
- The new settings need the new version: an older sidera refuses a `sidera.yaml` that has them.

### 0.28.0

- **Clearer pages of `sidera serve`** ([spec](.specs/sidera-serve-clear-pages.md)): a voyage says what its course does, in the words of the course's docstring, and the list of voyages has the first sentence of it. *Effect* says whether the course only reads, makes changes or runs actions, and opens the list of its operations. *Simulate* and *Apply* are beside the title when there is nothing to choose, and optional parameters are folded.
- **Plainer words on all pages**: *Notifications* for "Notices" and "Who is told", *Hosts* for "Only", *Abandon* for "Give it up", *Revoke* for "Take back", and more.
- **Colours in the scripts** that the tab *command* of a run shows: comments, strings, variables, keywords and commands.
- **When the connection breaks** in the middle of a request, the page says that the request may have been carried out. It said that it could not be sent, and who clicked again could start a second run.
- **For programs that embed the engine:** `engine.Course` has `Summary` and `Doc`, also in its JSON.
- **`file.line`, `file.block` and `file.replace` know lines that end with CR LF**, as on Windows: they compare without the CR, and what they add ends the same way.
- **`file.line` with `state = "absent"`** has nothing to do when the file does not exist. It failed.
- **`file.block` refuses a file that has the block twice**, where it changed the first one.
- **Compared with Ansible** ([spec](.specs/sidera-ansible-comparison.md)): 256 cases run through both, on five systems. The manual has a chapter *Coming from Ansible*, with the differences that are meant.
- **Fixed:** on Alpine, a user made by `user.user` could not sign in with an SSH key; `comment = ""` did not remove a comment; `masked = False` failed when the service itself does not exist.
- **Fixed:** a detached command whose host stays away fails as `unreachable` also when the time ends in the middle of a try. It was of kind `error`.

Before upgrading:

- End or resume the interrupted runs first: a run resumes only with the version of sidera that started it.
- An expression of `file.line`, `file.block` or `file.replace` that looks for the CR of a file with CR LF, such as `\r$`, no longer matches: leave the `\r` out.

### 0.27.0

- **Commands that survive a lost connection** ([spec](.specs/sidera-detached-commands.md)): `detach = True` on `cmd.run` and `cmd.sh`. The call waits for the end of the command as before, but the command no longer depends on the connection. If the connection is lost, sidera connects again and goes on waiting. If a durable run is cut short, the resumed run waits for the same command: it is not started twice, and no person is asked. `_timeout` holds on the host itself.
- **The new error kind `lost`**: a detached command is gone and left no exit code, for example because its host restarted.
- **For plugins:** an operation that acts can say with `FoundAgain` how a repeated call finds what the first one started, and `Ctx.Again()` tells it that there may be something to find.

Before upgrading:

- End or resume the interrupted runs first: a run resumes only with the version of sidera that started it.

### 0.26.2

- **A resumed run gives back every host.** When a controller or a worker died and another one went on with its run, a host where nothing was left to do stayed taken for up to ten minutes after the run had ended, and other runs failed there with "leased by run ...".

Before upgrading:

- Nothing to change.

### 0.26.1

- **`sidera serve` deletes what only a resume needs** a week after a run ended: a worker does so each hour. Until now these records stayed for ever. The first time after the upgrade it deletes all the old ones. Runs that can be resumed keep theirs.

Before upgrading:

- Nothing to change. Upgrade the web processes and the workers together, and let the runs of 0.26.0 end first.

### 0.26.0

- **The commands that ran on a host** ([spec](.specs/sidera-serve-commands.md)), on the page of a run: the + of an operation opens a third tab, `command`, beside `stdout` and `stderr`, with every script that ran for it, its arguments, and the files that it wrote and read. The logbook and the API have the same, in the events `script` and `exec`. Whoever may see a run can read its scripts.
- **The requests to services, with their answers** ([spec](.specs/sidera-plugin-requests.md)), in two more tabs, `request` and `response`: HTTP as a `curl` command, gRPC as one of `grpcurl`, with the secrets masked. `http.get` and `http.request` have them, and so do plugins that use the new recorders of the SDK, starting with `openstack` 0.3.0 and `lxd` 0.11.0.
- **The harness for plugins** fails when a plugin reports a secret that it was given, and `sdktest.Requests` gives a test the requests that a plugin reports.

Before upgrading:

- Upgrade the web processes and the workers of `sidera serve` together. A run goes on only with the version that began it: let runs of 0.25 end first.
- The logbook now keeps the text of every script that ran, once for each run, and what services answered. Whoever may read a run reads those too.
- Plugins work as before; those that report their requests also work with an older sidera, which leaves the requests out.

### 0.25.0

- **`sidera serve` tells people** when a run fails, stops or waits for an answer, when a voyage works again, and when a scheduled time was left out ([spec](.specs/sidera-serve-notices.md)). It sends e-mail, posts to Slack, Mattermost or Rocket.Chat, and calls webhooks, signed as [Standard Webhooks](https://www.standardwebhooks.com) says. An administrator makes the rules on the page of a voyage or a project; the page Notices shows what was sent and what was not. What could not be sent is tried again for a day.
- A message has names, times and a link, never an error, a question, a parameter or a host. A place hears of the same event of a voyage once an hour, except when a run waits for a person.
- **Plugins can bring channels**: a small Go program with one function adds another way out ([example](docs/example/notifier/main.go)).
- **An icon and the details of the version** in the Windows binary, as the properties of the file show them.

Before upgrading:

- Upgrade the web processes and the workers of `sidera serve` together: this version changes the tables of the server, and 0.24.0 does not start on them afterwards.
- A run goes on only with the version that began it: let runs of 0.24 end first.
- Channels and their secrets are in the configuration of the workers, which read it when they start. Without channels nothing is sent, as before.

### 0.24.0

- **Voyages at set times in `sidera serve`** ([spec](.specs/sidera-serve-schedules.md)): an administrator gives a voyage times as `cron` writes them, a time zone and values. Each time runs once, also when a worker dies with it; a time is left out while the run before goes on. An interrupted run that nobody can resume can be given up.
- **`approve()`: a course that waits for a person** ([spec](.specs/sidera-approve.md)), such as between the first host and the others. On a terminal sidera asks there; without one the run ends, and `sidera course resume RUN_ID --approve` goes on with it. In `sidera serve` the page of the run asks whoever has the role `approver`, and no worker waits meanwhile.
- **Disks, volumes and file systems** ([spec](.specs/sidera-disks.md)): `disk.list`, `disk.partitions`, `disk.volume_group`, `disk.volume` and `disk.filesystem` prepare a new disk of a Linux host, and make everything on it larger when the disk grows. None of them erases data, and none can be told to.
- **`file.tree`** makes a directory of the host the same as one of the project, and **`user.authorized_keys`** lets SSH keys in or takes them out ([spec](.specs/sidera-ansible-gaps.md)).
- **`system.sysctl`** sets kernel parameters, and **`system.mount`** mounts file systems and swap, now and at each start.
- `file.line` and `file.block` take `before`, to put a line in front of another one.
- `wait_for(h, condition = "login")` finds out whether sidera could log in again, while it still has a connection: for changes of a firewall or of `sshd`.

Before upgrading:

- Upgrade the web processes and the workers of `sidera serve` together: this version changes the tables of the server, and 0.23.0 does not start on them afterwards.
- A run goes on only with the version that began it: let runs of 0.23 end first.
- `approver` can now be granted on a voyage. Whoever has it on a project only also needs to see the fleet that the voyage uses.

### 0.23.0

- **A plugin from its package** ([spec](.specs/sidera-plugin-packages.md)): `sidera plugin install lxd`, without a file, takes the plugin that a `.deb`, `.rpm` or `.apk` put on the machine, copies it and pins it. A package alone changes no project, and neither does its upgrade. `sidera plugin list` shows the packaged plugins that a project does not use, and `plugin install` prints the hash, and the version that it replaces.
- **Pages for everyday use in `sidera serve`**: voyages can be changed; runs can be searched, and repeated with their values; the page of a run shows what each host had and what the course returned. Pages offer only what the reader may do.
- **What commands print**, on the page of a run: a small + beside a command opens its `stdout` and `stderr`, in two tabs. A command that fails has the same.
- One switch for the dark theme, which follows the system until it is used.

Before upgrading:

- Start the workers of `sidera serve` first: they change the tables of the server, and 0.22.0 does not start on them afterwards. Stop the web processes until then.

### 0.22.0

- **An API for programs in `sidera serve`** ([spec](.specs/sidera-serve-api.md)): a pipeline or a portal starts voyages and follows their runs over REST, under `/api/v1`. An administrator adds a program on the page *People and roles*, grants it roles, and makes a token, which ends after 90 days unless chosen otherwise. A request with an `Idempotency-Key` can be sent again and never starts a second run.
- The manual has pipelines for GitHub Actions and GitLab CI that start a voyage and wait for its run.
- *API* in the menu is a page to read the API and to try it, made by [openapi-ui](https://github.com/dihedron/openapi-ui). The description is at `/api/v1/openapi.yaml`.
- Times in the pages are in the time zone of the reader, and the form of the emergency user is folded away on the page to sign in.
- **Fixed**: a run that started while the database moved to another machine ended as refused. It now waits in the queue, and after five starts for a person.
- **Fixed**: a run whose worker was stopped while it got ready ended as aborted. The next worker now starts it.
- **Fixed**: the page of a run could go on showing *queued* when the run had begun as it opened.
- **Fixed**: after an upgrade, a browser could go on using the scripts of the older version.

Before upgrading:

- Start the workers first: they change the tables of the server, and 0.21.0 does not start on them afterwards. Stop the web processes until then.
- A run is resumed only by the version that started it: let runs of 0.21 end first.
- `program` is a reserved name now: a provider of `sign_in` cannot have it.
- For programs that use `pkg/engine`: a run that could not start because its database did not answer has the kind `away`, and no longer `usage`.

### 0.21.0

- **Signing in to `sidera serve` with the account of the organisation** ([spec](.specs/sidera-sign-in.md)): at a provider of OpenID Connect such as Keycloak, or with a password that an LDAP directory checks. The section `sign_in` of the configuration names the providers, and the groups whose members may sign in. Whoever leaves those groups is signed out within five minutes of use, and at once when the provider ends the session itself.
- Roles can be granted to the groups of a provider, on the page *People and roles*. The provider says who their members are.
- `local: emergency` keeps one local user, for when the provider is down; `local: no` keeps none. Without `sign_in`, everything stays as it was.
- SAML works through a broker such as Keycloak: the manual says how, and that who is removed at the provider of SAML stays signed in until their session at the broker ends.

Before upgrading:

- Start the workers first: they change the tables of the server. Stop the web processes until then.
- A run is resumed only by the version that started it: let runs of 0.20 end first.

### 0.20.0

- **Post-quantum key exchange over SSH** ([spec](.specs/sidera-post-quantum.md)): `ssh.post_quantum: require` in `sidera.yaml` refuses a host without one, before the login. By default sidera prefers it, as before. The new event `host.connect` says what each connection got, and `sidera logbook show` names the hosts with a classical exchange. `known_hosts` may hold ML-DSA keys, and `local.ssh_key` makes one with `type = "mldsa44-ed25519"`.
- **Changed**: sidera no longer offers key exchanges with SHA-1.
- **Fixed**: a call that was cancelled while it wrote a file could leave `.sr.XXXXXXXXXX` next to it, with a part of the content, on hosts whose shell is `dash` or BusyBox.
- **Tested**: `sidera serve` in production mode for eight hours under faults, and targets with Ubuntu 26.04, AlmaLinux 10 and Rocky Linux 10.

Before upgrading:

- A server that has only key exchanges with SHA-1 is no longer reached: update its SSH server.
- Files `.sr.XXXXXXXXXX` that earlier versions left on hosts stay there. They can be deleted while no run is going on.
- A run is resumed only by the version that started it: let runs of 0.19 end first.

### 0.19.1

- **Fixed**: a run whose controller was lost, or cut off from the database, could not go on elsewhere until PostgreSQL noticed, which takes two hours by default. sidera now asks PostgreSQL to notice within a minute, and another worker of `sidera serve` takes the run over then.
- **Fixed**: a worker of `sidera serve` that was cut off from the database could hang on its last query for up to a quarter of an hour, and took no runs meanwhile. On Linux, a connection now fails after 20 seconds without an answer.
- **Fixed**: in an editor, the hover of an operation namespace, such as `cmd`, lists its operations. It showed only the name.

Before upgrading: a connection pooler between sidera and PostgreSQL has to accept `tcp_keepalives_idle`, `tcp_keepalives_interval`, `tcp_keepalives_count` and `tcp_user_timeout` as startup parameters.

### 0.19.0

- **A language server** ([spec](.specs/sidera-language-server.md)): `sidera lsp` answers an editor about the modules of a project, with hover, completion, signature help, definitions, references and the findings of `course preflight`. It runs no course, fetches nothing and resolves no secret. The manual has the settings for some editors, and [sidera-vscode](https://github.com/dihedron/sidera-vscode) is an extension for VS Code.
- **Production mode of `sidera serve`** ([spec](.specs/sidera-serve.md)): it reads a configuration, and its pages and its runs are processes apart (`--role web` and `--role worker`). The pages hold no key and no credential. Several workers share the runs, and one takes over those of another that is lost. TLS, a list of the plugins that may start, and an end to the events of old runs. The packages bring units of systemd, which do not start by themselves.
- **The audit log of `sidera serve` goes to syslog too**, one JSON object for each entry.
- **Fixed**: `local.ca` renews a CA with the name and the key identifier that it had. Clients no longer found a CA made by `openssl`, once renewed, from the certificates that it had signed.
- **Fixed**: `course test` calls the answer functions of mocks one at a time. Tasks that ran at once could lose what one of them wrote to a list or a dict.
- **Fixed**: a run whose deadline passes while a plugin starts ends with exit status 4, not 3.
- **Fixed**: `module show` no longer panics on a source with bare carriage returns.
- The star of the logo is turned by 14 degrees, and its S is as thin as before.

Before upgrading:

- Nothing to change in courses. A run that 0.18.0 started is resumed by 0.18.0 only.
- `sidera serve` changes its tables at the first start, and 0.18.0 does not start on them afterwards.

### 0.18.0

- **A host names the key to log in with** ([spec](.specs/sidera-lifecycle.md)): `ssh_key = secret("file:secrets/ssh")` on `host()`, `group()`, a JSON fleet or a fleet plugin. The key is read when sidera connects, so a course can make the key, make the machine and log in to it in one run. It is the only key that the host is offered.
- **A time limit for event handlers**, in Go programs that use `pkg/engine` ([spec](.specs/sidera-library.md)): a call of `Events` has 30 seconds, or `EventTimeout`. A handler that never returned held the run for ever.
- **Fixed**: the hint of a missing `REQUIRES` writes the range as `[VERSION,)`.
- The S of the logo is thicker, and its two halves are alike.

Before upgrading:

- Nothing to change in courses. A run that 0.17.0 started is resumed by 0.17.0 only.
- Go programs that use `pkg/engine`: `Events` of `Run` and `Resume` is now `func(context.Context, engine.Event) error`.

### 0.17.0

- **Keys, passwords and certificates made in the project** ([spec](.specs/sidera-lifecycle.md)): `local.password`, `local.ssh_key`, `local.ca` and `local.certificate` make them once and keep them, so that a course can prepare what an installation needs.
- **Three marks of operations** ([spec](.specs/sidera-operation-marks.md)): each operation **reads**, **ensures** a state or **acts**. `sidera operation list` shows the mark, and `sidera course show` and `course preflight` say which operations the entry function can reach.
- **The documentation of a module, without its source** ([spec](.specs/sidera-language-server.md)): `sidera module show FILE` prints the functions, their arguments, results, failures and examples, and the operations that each one runs, as text or with `-o json`. With `--strict` it fails when something is not documented.
- **Every operation and builtin is documented in full**: what it does, when it fails, and an example, in `sidera operation show` and in the manual, which has a new chapter on the builtins.
- **Fixed**: a run whose deadline passes while it is still made ready ends with exit status 4, as one whose deadline passes later.

Before upgrading:

- Nothing to change in courses. A run that 0.16.0 started is resumed by 0.16.0 only.
- Released plugins go on working. The source of a plugin needs a change when it is built with this SDK: `Effect` (`sdk.Reads`, `sdk.Ensures`, `sdk.Acts`) replaces `Idempotent`, and an operation that reads has a `Check` only.

### 0.16.0

- **A web application in the binary, as a first look** ([spec](.specs/sidera-serve.md)): `sidera serve --dev` gives courses to people who do not use a terminal. They choose what to run in a browser, see what it would change, apply it, follow it, cancel and resume it. Projects come from a Git repository, whose commits somebody approves before anything uses them, or from a directory. Users have roles on projects, fleets and voyages (a voyage is a course tied to a fleet), and an audit log says who did what. It needs PostgreSQL 15 or later. Only the development mode is there: one process, on this machine's own address, with local users.
- **sidera as a library** ([spec](.specs/sidera-library.md)): `pkg/engine` loads, simulates, applies, follows and resumes courses from a Go program. The command line runs on it.
- **`sidera course show FILE`** prints the parameters of a course, and the versions, plugins and tools that its modules ask for, as text or with `-o json`.
- **Fleets in JSON**: `--fleet FILE.json` takes hosts, groups and variables as data, for fleets that another program writes. It is read strictly and never evaluated.
- **Security**: with `sslmode=verify-ca` and no `sslrootcert` in `state.url`, sidera 0.14.0 and 0.15.0 accepted a PostgreSQL whose certificate was for another host name, if a public authority had signed it (GHSA-w722-7wvf-5whx, in the database driver). It now checks the name.

Before upgrading:

- **sidera is under AGPL-3.0-only.** Running sidera asks nothing new of you, and your courses and modules stay yours. A plugin or a program that links sidera's Go packages, the plugin SDK among them, must be under a compatible license when you distribute it.
- With `sslmode=verify-ca`, name the authority of the database in `sslrootcert`, or its certificate must be for the host name in `state.url`.
- Nothing to change in courses. A run that 0.15.0 started is resumed by 0.15.0 only.

### 0.15.0

- **`Ctx.Key()` in the plugin SDK**: a key of the call, the same when a resumed run repeats it. A plugin names with it what a repeated call must find again, or gives it to a service as an idempotency token. It is a new field of the plugin protocol; plugins built before go on working.
- **Fixed: a run cut short left a temporary directory on a host**, when it stopped after `file.tempdir` had made the directory and before its answer was recorded. The resumed run made another one, and nothing removed the first ([spec](.specs/sidera-durability.md) §4.5). It was empty and private to its user.
- **Fixed: a run interrupted while it took the lease of a host kept every later run off that host**, with "another controller is taking the lease", until somebody removed `/tmp/.sidera-lease`. Ctrl-C, SIGTERM or an operation's deadline at that moment did it.

Before upgrading:

- Nothing to change. A run that 0.14.0 started is resumed by 0.14.0 only.

### 0.14.0

- **Runs that stopped can go on** ([spec](.specs/sidera-durability.md)): with `state.url` in `sidera.yaml`, sidera records each step of a run in PostgreSQL. After a crash, a Ctrl-C or a lost connection, `sidera course resume RUN` repeats nothing that was recorded, and names the operations that were under way. `sidera logbook list` shows the runs that can go on, and `sidera logbook discard` drops one. The records are sealed with `state.key`. Without `state.url`, nothing changes.
- **Files are judged before they replace the old ones** ([spec](.specs/sidera-safe-changes.md)): `validate = ["visudo", "-cf", "{}"]` in `file.content`, `copy`, `line`, `block` and `replace`. If the program refuses the new file, the old one stays.
- **`h.as_user("root")`** ([spec](.specs/sidera-conveniences.md)): the same host, whose operations run as that user, instead of `_become` on every call. Host sets have it too.
- **Templates in files, with functions**: `template.render(src = "templates/app.conf.tmpl", ...)`, and `default`, `join`, `indent`, `toYaml`, `shquote` and others, with the names and the order of arguments of Sprig.
- **`@std//net.star`, `@std//version.star` and `@std//path.star`**: networks and addresses, versions that software reports, and paths.
- **`file.attrs(recurse = True)`** sets the modes and the owner of a tree, safely against an account that swaps directories for links meanwhile.
- **`pkg.package(names = [...])`** installs or removes several packages in one transaction; **`service.service(masked = True)`** masks a systemd unit; `facts.gather` gives the `options` of each mount.
- **Fleet plugins may name jump hosts and secrets**: a host's `password` and `become_password` as references, and only those that `sources.NAME.secrets` in `sidera.yaml` allows.
- **Fixed**: scripts with CRLF line endings, from a checkout on Windows, reach the host with LF. Removing a user's home on Alpine is safe against that user. `mode` on a setgid directory settles, where every run reported a change. `course preflight` and the run check the tools of `cmd.run` when `argv` is a tuple.

Before upgrading:

- Nothing to change in courses. To resume runs, sidera needs a PostgreSQL that it can reach, and makes its tables there.
- A fleet plugin whose source has a setting of its own named `secrets` is refused: the name is sidera's now. None of the published plugins has one.

### 0.13.2

- **`pkg.package` takes a branch of an OpenBSD package**, such as `jdk%21`. It refused the `%`, and without it `pkg_add` has several versions to choose from and installs none.

Before upgrading:

- Nothing to change.

### 0.13.1

- **A connection cut at the start is tried again**, up to four times, on any host: OpenBSD 8.0 now and then resets an SSH connection as it accepts it, up to one in twelve in the lab, and the run failed with the host `unreachable`. sidera does so only before the server has shown its key, when nothing has run and nothing was sent to log in.
- The manual calls the main course of a project `main.star`.

Before upgrading:

- Nothing to change.

### 0.13.0

- **Ranges of versions are intervals** ([spec](.specs/sidera-versions.md) §2): `[0.13.0,)` is 0.13.0 and later, and `[0.6.0,0.8.0)` is 0.6.0 and later, before 0.8.0. A square bracket includes the version next to it, a round one excludes it.

Before upgrading:

- **Write every range again**: `">=0.12.0"` becomes `"[0.13.0,)"`, and `">=0.6.0 <0.8.0"` becomes `"[0.6.0,0.8.0)"`, in the `REQUIRES` of courses and modules and in `sdk.Plugin.Sidera`. The comparisons of 0.12.0 are refused, and 0.12.0 does not read intervals.
- **Every plugin needs a new version**: sidera-lxd-plugin 0.6.0, sidera-vault-plugin 0.3.0 and sidera-sops-plugin 0.3.0, or your own with its range written again. Use sidera-module-library 0.6.0 or later.

### 0.12.0

- **Declared versions, checked before a run** ([spec](.specs/sidera-versions.md)): a module says which versions of sidera, of the plugins and of other modules it works with (`REQUIRES`), and a plugin says which versions of sidera. sidera compares all of it before anything runs and before a plugin gets its settings, and lists every problem at once (kind `incompatible`, exit status 3). `module lock`, `plugin install` and `plugin lock` pin nothing that does not fit. `module show` and `plugin list` print the ranges.

Before upgrading:

- **Every course needs `REQUIRES`** with `sidera`, as does every module that another repository loads. A file that loads `@op//` operations of a plugin, or `@git//` modules at a version, names their ranges too. `sidera course preflight` says what is missing.
- **Every plugin needs a new version**: sidera-lxd-plugin 0.5.0, sidera-vault-plugin 0.2.0 and sidera-sops-plugin 0.2.0, or your own rebuilt with the SDK of 0.12.0 and `sdk.Plugin.Sidera` set. Use sidera-module-library 0.5.0.
- `requires` is a new predeclared name, and `REQUIRES` a reserved name for a module's globals.

### 0.11.0

- **FreeBSD, OpenBSD and NetBSD hosts** ([spec](.specs/sidera-bsd.md)): every built-in operation works on FreeBSD 15, OpenBSD 8.0 and NetBSD 11 (amd64), or refuses with the reason before it changes anything. Packages come from `pkg`, `pkg_add` and `pkgin`, services from each system's rc.d. The manual says what differs on each. `make lab-bsd` runs the engine against virtual machines of the three.
- **Fixed on those systems**: a host name that was lost at the next boot, `user.user` that never ended on FreeBSD, and `system = True`, which made an ordinary user on NetBSD.
- **The showcases are gone** from this repository: they are modules of [sidera-module-library](https://github.com/dihedron/sidera-module-library).

Before upgrading:

- Nothing to change.

### 0.10.3

- **`service.service(..., daemon_reload = True)` sees a unit that takes the place of a package's**: when systemd had already loaded a unit from a package, a new one of the same name in `/etc/systemd/system` was not read, because systemd does not report that it needs a reload then, and the package's kept running. It is now read.

### 0.10.2

- **`sdktest.SecretSource` gives the plugin its settings**, from the `sidera.yaml` of a project, as a run does: a secret source that needs an address or a token can now be checked with it. A case with neither `Want` nor `WantErr` takes any value, for a dynamic secret, and every value the plugin returns is watched for in its errors and events.

Before upgrading:

- `sdktest.SecretSource` takes the project's root after the plugin: `SecretSource(t, plugin, "", cases)` for a plugin without settings.

### 0.10.1

- **A secret source is closed at shutdown**: a source with a method `Close(ctx)` has it called when the plugin shuts down, after the run, so a plugin that logged in for its secrets, such as with AppRole, can revoke its token.

### 0.10.0

- **Secret sources** ([spec](.specs/sidera-secret-sources.md)): a plugin pinned in `sidera.lock` can serve a secret backend, so that a course writes `secret("vault:kv/db#password")`. sidera reads each reference once per run, keeps the value in memory only, masks it everywhere, and gives the plugin back its leases when the run ends, however it ends. A plugin's own settings take `env:` and `file:` secrets only. `course preflight` reports a reference to a backend that no plugin serves, and `sidera plugin list` shows which plugin serves which backend. Plugin authors get `sdk.Plugin.Secrets` and the `sdktest.SecretSource` check. The plugins for Vault and OpenBao (`vault:`) and for SOPS files (`sops:`) come next, as releases of their own.

Before upgrading:

- The plugin protocol gains the `SecretSource` service and `Manifest.secret_backends`. Plugins keep working unrebuilt.
- A secret reference to a backend other than `env:` or `file:` that no plugin serves is now a `course preflight` finding.

### 0.9.0

- **Text in courses** ([spec](.specs/sidera-course-text.md)):
  - `re.match`, `re.search`, `re.find_all`, `re.split`, `re.sub` and `re.escape`, on RE2. Their time is linear in the text, and each call counts against the step budget by the text's size. `course preflight` compiles the patterns written as literals.
  - `yaml.encode`: keys sorted, no anchors or tags, and strings quoted where a YAML 1.1 or 1.2 reader would take them for something else. With a secret in the value, the result is a secret.
  - `format.table`, for aligned columns.
  - `log.*(style = "ok" | "warn" | "error" | "em")`, painted by the terminal output when it shows colours.

Before upgrading:

- `re` and `format` are new predeclared names, and `style` is now a reserved field of `log.*`: a course that uses them as its own names must rename them.

### 0.8.0

- **What a module needs and provides** ([spec](.specs/sidera-module-tools.md)): a module declares `TOOLS = tools(required = [...], optional = [...], provides = provides(packages = [...], tools = [...]))`. Beyond `sh`, its builtins and the utilities every target has, a module runs only what it declares, and installs no package it does not declare. `sidera course preflight` reads the scripts of `cmd.*` to check it, and refuses code it cannot read, such as `eval`, `sh -c`, a command in a variable or `find -exec`. The run checks what is computed (`undeclared`), and looks for the `required` tools on each host before the module's first operation there (`missing_tool`). `facts.tools` says which tools a host has, and `sidera module show` prints a module's declaration.
- **The module that makes a call** is the innermost one in the source: an operation called through `attempt` or `retry` in a module from Git now finds its `src` files in the module's tree.

Before upgrading:

- Every module that runs more than the base set, or installs packages, needs its `TOOLS`. Without them, `course preflight` and `course test` report findings, and runs fail with `undeclared`. `TOOLS` is now a reserved name for a module's globals.
- Scripts that run code as text (`eval`, `sh -c`, `xargs`, `find -exec`, a command in a variable) must be rewritten with literal commands. A shell fed a quoted here-document (`bash -s <<'EOF'`) is read and allowed.

### 0.7.1

- **The sidera Manual**, attached to the release as a PDF: setup, operation, the language, plugin development, architecture and design, with appendices on the environment, the exit statuses and the words of sidera. Its sources are in `docs/`, and `make docs` builds it.
- **A `bash` scriptlet on a host without bash** fails with `missing_tool` and runs nothing (spec §10). Before, the plugin got exit code 127, or, as root through `doas`, an error saying that becoming root had failed.
- **Plugins start in the project's directory**, where the paths of their `project_file` arguments start.

### 0.7.0

- **Hosts a fleet source cannot reach** (spec §5): a source that knows a host but has no address for it, such as an LXD instance still starting, marks it `unreachable` with the reason. The host is in the fleet and in `sidera fleet show`. It is never dialled, not even by its name, and each operation on it fails as unreachable, naming it. The other hosts run, and so do courses that call the plugin's API only. Before, the LXD source failed the whole fleet.
- **`ca_pem` in `http.get` and `http.request`**: the CA to trust, as text (a secret too), next to `ca`, a file of the project.
- **The soak run** ([spec](.specs/sidera-soak.md), `test/lab/soak/`): about 55 hosts for hours, with drift, faults, a controller killed mid-run, concurrent runs, plugin churn and limits. Its first night found the LXD plugin's dropped file reads, fixed in sidera-lxd-plugin 0.3.1.

Before upgrading:

- The plugin protocol gains `Host.unreachable`. Plugins keep working unrebuilt. A fleet source sets it with the SDK of 0.7.0 (`sdk.FleetHost.Unreachable`), as sidera-lxd-plugin 0.4.0 does.

### 0.6.0

- **Modules from Git** ([spec](.specs/sidera-git-modules.md)): `load("@git//github.com/OWNER/REPO:PATH.star@v1.0.0", ...)`. `sidera module lock` pins each repository and ref to a commit and a hash of its files in `sidera.lock`, and every run checks the hash before anything loads. `module vendor` copies the pins into `vendor/modules/` for offline runs, `module list` shows their state, and `--offline` on the course commands fetches nothing. Fetching uses the controller's `git`, with https and ssh only and no hooks, submodules or checkout. Inside a module, `//` and `src` paths stay in the module's own tree. The first library is [sidera-module-library](https://github.com/dihedron/sidera-module-library).
- **`sidera course test`** ([spec](.specs/sidera-course-test.md)): the `test_*(ctx)` functions of `*_test.star` files run against mocked operations (`mock.op`, `mock.calls`, `assert.*`). No host or plugin is reached, except `local.read`, which reads the project.
- **`sidera course preflight` checks statically** ([spec](.specs/sidera-preflight.md)): operation names, with "did you mean", required and unknown arguments, literal types and options, the files that `src` names, and futures that escape without `join`. Each finding is `FILE:LINE:COL: message`.
- **`project_file`** in the plugin protocol marks the inputs that name a file of the project; `std` marks `src` with it.

Before upgrading:

- A course that preflight accepted before may now have findings (exit 3): fix them, as they are calls that would fail at run time.
- A `sidera.lock` with `modules` is refused by sidera 0.5.0 and older.
- Plugins whose inputs name a project file should mark them with the SDK tag `project_file` and be rebuilt, so that modules from Git can pass their own files. Unmarked plugins keep working.

### 0.5.0

- **`sidera course simulate`**, check mode ([spec](.specs/sidera-simulate.md)): it calls each operation's Check, never Apply, and reports what would change. An output known only after apply (`known_after_apply`, such as a new VM's address) is **Unknown**: it flows through attributes, formatting and containers, and a call that takes one is reported as *would run, inputs unknown*, not sent. `is_known(v)` tests for it. A simulation takes no lease, and `--accept-new-hostkeys` trusts a new key for that run only.
- **`--detailed-exitcode`** on `course apply` and `course simulate`: exit 2 when a call changed something, or would change or run.
- **`sdktest.Idempotent`** simulates first and fails if the Check made the change.
- `logbook list` shows each run's mode.

Before upgrading:

- Nothing to change. With sidera-lxd-plugin 0.3.0, a call that would change an LXD object returns its `json`, `ipv4` and `addresses` as Unknown in a simulation: gate what asks the machine with `if not is_known(vm.out.json): return`.

### 0.4.0

- **sidera**: the product, until now *sidereal*, is **sidera**, Latin for "the stars" (spec §13, Names): the binary, the Go module `github.com/dihedron/sidera`, the project files, the user's directories, the environment, the plugin protocol's package `sidera.plugin.v1` and the plugins, starting with [sidera-lxd-plugin](https://github.com/dihedron/sidera-lxd-plugin) 0.2.0.
- **The lab on ZFS**: the lab's pool can be a dataset of the host's ZFS pool (`LAB_STORAGE_DRIVER=zfs`), with copy-on-write disks and snapshots; it builds from scratch and a second `up` changes nothing.

Before upgrading:

- Install `sidera` and remove `sidereal`: nothing reads the old names. In each project, rename `sidereal.yaml` to `sidera.yaml`, `sidereal.lock` to `sidera.lock` and `.sidereal/` to `.sidera/`; move `~/.config/sidereal` to `~/.config/sidera` and `~/.local/share/sidereal` to `~/.local/share/sidera`; rename the `SIDEREAL_*` variables to `SIDERA_*`.
- Plugins built for sidereal do not load: install sidera-lxd-plugin 0.2.0 (`sidera plugin install lxd@0.2.0 ./sidera-lxd`), and rebuild your own against `github.com/dihedron/sidera/pkg/sdk`.
- Instance settings of the LXD fleet source are now `user.sidera.*` (`user.sidera.user`, `user.sidera.address`...).

### 0.3.1

From rebuilding ligo's lab with courses:

- **Leases**: a run that reaches one machine through two host values (the same runtime host built twice) no longer warns that the lease was not released.

### 0.3.0

The gaps found rebuilding a whole lab (veho's: an LXD VM, an LXD inside it, a PostgreSQL cluster, Garage, Keycloak, OpenLDAP, Nexus, two OCI registries and a proxy) with courses only:

- **A jump through a host made at run time** (spec §5): `host(jump = h)` takes a Host value, such as a VM a course has just built, besides the name of a fleet host.
- **Templates with secrets**: `template.render` with secrets among its data returns a secret, so a configuration file that holds passwords goes to `file.content(secret_data = ...)` and never shows in events.
- **`file.unpack(host_src = ...)`**: unpacks an archive already on the host, such as one `file.download` brought, and keeps it.
- **`cmd.ensure(env = ..., secret_env = ...)`**: the same environment for the check and the apply, so an idempotent script takes a password without it being an argument.
- **`http.get` and `http.request`**: `ca` trusts a private CA (a file of the project), `user` and `password` (a secret) authenticate, `secret_body` sends a secret body; the Authorization header is dropped on a redirect to another host.

Before upgrading:

- `http.request(body = ...)` takes text, as `file.content(data = ...)` does: write `body = "x"` where 0.2.0 took `body = b"x"`.

### 0.2.0

- **Host keys from fleet sources** (spec §5): a fleet plugin may supply each host's public keys, read through a channel other than SSH's, such as a hypervisor's API. They replace `known_hosts` for that host, as `host_key` of `host()` does, so its first connection is checked strictly too; `fleet show` says which plugin supplied them.

Before upgrading:

- Nothing to change: the field is new in the protocol (`host_keys` of `Host`, `sdk.FleetHost.HostKeys`), and fleet plugins built against 0.1.0 keep working without it.

### 0.1.0

- **The words of a star journey** (spec §13, Names): a program is a **course**, the hosts are the **fleet**, the run records are the **logbook**. `course apply`, `course preflight`, `fleet show` and `logbook list | show | diff` replace `play run`, `play lint`, `inventory show` and `record list | show | diff`.

Before upgrading:

- Rename `inventory.star` to `fleet.star`, and the setting `inventory:` of `sidera.yaml` to `fleet:`.
- In programs, write `ctx.fleet` for `ctx.inventory`.
- On the command line, `-f` / `--fleet` replaces `-i` / `--inventory`; `course apply` has no `--check` (check mode will be `course simulate`).
- Events: `inventory.built` is now `fleet.built`, and the key `play` of `run.start` is now `course`. `run_id`, `run.start` and `run.end` keep their names.
- Fleet plugins: `InventorySource` is now `FleetSource` in the protocol, and `sdk.Plugin.Inventory` is now `sdk.Plugin.Fleet`; rebuild them against this SDK. Other plugins keep working.

### 0.0.3

- **`local.write`**: writes text to a file of the project, such as the host keys of machines a play has made, for later runs and tools. It stays inside the project, writes atomically, takes no secrets, and replaces a file that differs only with `overwrite = True`.

### 0.0.2

- **`host_key` on `host()`**: the play can give a host's public keys, for example those of a machine it has just built; the client then offers only their algorithms, a mismatch is a permanent `unreachable`, and `known_hosts` is neither read nor written for that host.
- **`local.read`**: reads a file of the project as text, such as a cloud-init template; like every operation, a replay returns the recorded content.
- **Plugins**: the first plugin, [sidera-lxd-plugin](https://github.com/dihedron/sidera-lxd-plugin) 0.0.1, manages LXD (see Plugins below).

### 0.0.1

- **Plays in Starlark**: modules, `inventory.star`, parameters, `play run` and `play lint`; programs always end, and see no clock, randomness or environment except through `ctx`.
- **Scheduling**: parallel, serial, spawn and join, failure policies, limits and deadlines.
- **Inventory**: hosts, groups, host sets with a selection language, inventory plugins, and `inventory show`.
- **Plugins**: a Go SDK with a conformance harness (`pkg/sdk`), plugins pinned by hash in `sidera.lock`, operations on hosts, on APIs and on the controller.
- **SSH**: strict host keys, keys, certificates, agent and jump hosts, `sudo` and `doas`, atomic file transfer, and a lease that keeps two runs off one host. A target needs `sshd` and a POSIX `sh`, nothing else.
- **Core operations**: `cmd`, `file`, `user`, `pkg`, `service`, `facts`, `conn`, `system` and `http`. A second run changes nothing.
- **Output**: a live view on a terminal, plain and JSON events, run records with `record list`, `show` and `diff`; values marked secret are redacted in logs, events, errors and records.
- **Modules**, in [sidera-module-library](https://github.com/dihedron/sidera-module-library): OpenBao, Kafka, Patroni, OpenLDAP with Keycloak, and the CIS hardening of Ubuntu 24.04 and of Rocky Linux 9, which scores 100% in OpenSCAP.
- **Signed releases**: archives for Linux, macOS and Windows, and `.deb`, `.rpm` and `.apk` packages for Linux.

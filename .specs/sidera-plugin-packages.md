# Plugins as packages of the operating system

Status: **done**, in 0.23.0 (approved on 2026-12-29, with the points at the end). Backlog B-38, the part on packages.

## 1. Purpose

Somebody who installed sidera from its `.deb`, `.rpm` or `.apk` installs a plugin in the same way, and not by unpacking an archive:

```bash
sudo apt install ./sidera-lxd-plugin_0.10.0_linux_amd64.deb
cd my-project
sidera plugin install lxd
```

Not here: installing from a URL or a registry; a repository for apt, dnf or apk, so that packages are downloaded by hand for now; Windows and macOS, where `sidera plugin install NAME@VERSION FILE` stays as it is.

## 2. Decisions

| Question | Choice | Why |
| --- | --- | --- |
| Where a package puts the binary | `/usr/lib/sidera/plugins/NAME/VERSION/PLATFORM/sidera-plugin-NAME` | The layout of the directory of the user, so the same code finds both |
| What starts a plugin | Its pin in `sidera.lock`, as today. A package alone starts nothing | Installing a package on a machine must not change what a project runs |
| Copy, or run from `/usr/lib` | `plugin install` **copies** the binary to the directory of the user, as it does with a file | The package manager replaces the old version when it upgrades. A project that pins the old one still has its copy, and works |
| Which version | The one that is packaged. `plugin install lxd@0.10.0` fails if another one is | One version of a package is installed at a time |

## 3. The command

`sidera plugin install NAME[@VERSION] [FILE]`

- With `FILE`, as today; the version is then required.
- Without it, sidera looks in `/usr/lib/sidera/plugins`. It copies, tries and pins what it finds, by the code that does so for a file. If there is nothing, the error names the directory and the package to install.
- If the project pinned another version, the command says which one it replaces.

`sidera plugin list` also shows the packaged plugins that the project does not pin, or pins in another version, with the state `packaged`. It does not start them.

`sidera plugin lock` and the start of a run do not look in `/usr/lib`: a run never copies anything by itself.

The worker of `sidera serve` needs nothing new. The administrator runs `plugin install` as `sidera-worker`, and allows the plugin by its hash in `serve.yaml`, as today.

## 4. The packages

- One for each plugin, named as its repository: `sidera-lxd-plugin`, `sidera-openstack-plugin`, `sidera-vault-plugin`, `sidera-sops-plugin`; for amd64 and arm64.
- They hold the binary (root, 0755), the licence and the README. They have no scripts, no service and no settings.
- The binary is the one of the archive of the same release, byte for byte, so that the hash in `sidera.lock` is the same whichever way it was installed.
- They depend on the `sidera` package, from the version that has this command. The packages of sidera have epoch 1, which the dependency of the `.deb` and the `.rpm` must name (`sidera >= 1:0.23.0`).
- They are signed as those of sidera are, the `.deb` and the `.rpm` with the packaging key of the plugin; the `.apk` is not signed, and needs `--allow-untrusted`.

## 5. Threat model

| Threat | Mitigation | What remains |
| --- | --- | --- |
| A package is changed on its way | The signature, and the checksums of the release | `apt install ./FILE` and `dpkg -i` do not check the signature of a file by themselves, and an `.apk` has none: the manual says how to check |
| An upgrade of a package changes what a project runs | The project runs its own copy, and only if its hash is the pinned one | |
| Another user of the machine puts a plugin in the system directory | Only root writes there | Root can change everything here, sidera included |
| A package runs code as root when it is installed | It has no scripts. A test looks for them in each built package | |
| `plugin install lxd` pins something that nobody looked at | It prints the name, the version and the hash; the change of `sidera.lock` is reviewed with the project | As with a file today: the first pin trusts what is there |

## 6. Tests

- Go: found, not found, another version, a pin replaced, a packaged binary that is not the plugin that its path says; `plugin list`. The directory is an option of the code, so that no test touches `/usr/lib`.
- Packages, in containers of Debian, Ubuntu, AlmaLinux and Alpine: install sidera and the plugin, `plugin install lxd`, `plugin list`; upgrade the package, and see that the project still has its old version; remove it.
- That the binary of the package and that of the archive have one hash, in the release workflow.

## 7. Steps

1. sidera: the command, the list, the manual.
2. `sidera-lxd-plugin`: the package, tried in containers.
3. The other three plugins, with the same configuration.

## 8. Approved

1. A package only puts the plugin on the machine. Each project still pins it, with `sidera plugin install lxd`.
2. The package depends on the `sidera` package: who has sidera from an archive uses the archive of the plugin too.
3. No repository for apt, dnf or apk for now.

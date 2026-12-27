# Conveniences for courses

- **Status:** Approved, 2026-12-27
- **Backlog:** B-9, B-14, B-16, B-18, B-21, B-25
- **Spec sections:** core engine §3 (language), §5 (fleet), §6 (operations), §8 (explicit data), §9 (plugins)

Six small additions, most useful first. Each can be released alone.

## 1. `h.as_user("root")`: one `_become` for many operations (B-18)

The CIS course writes `_become = True` 80 times.

```python
def harden(h):
    root = h.as_user("root")
    file.attrs(root, path = "/etc/shadow", mode = "0600")
    service.service(root, name = "auditd", state = "started")
    cmd.query(h, script = "id")            # still the login user
```

- It returns a host value: the same host, whose operations run as that user unless a call says otherwise. `_become = False` on a call goes back to the login user.
- A host set has it too: `parallel(web.as_user("root"), harden)`.
- Nothing is hidden: the choice is in a value that the course makes and passes on. A module that receives `root` runs as root, which the caller decided.
- Both values are one host to locks, leases, events and `--limit`. They are equal only if their user is the same.
- Operations that do not run on a host are not affected.

## 2. Small gaps in operations (B-21)

- `service.service(masked = True | False)`: systemd only. A masked service is disabled too; it can be neither started nor enabled in the same call. Elsewhere `masked = True` is an error of the kind `unsupported`, and `masked = False` does nothing.
- `pkg.package(names = [...])`, instead of `name`: a list, installed or removed in one transaction where the package manager has them. The diff names each package, `out.versions` maps each name to its version. `version` needs a single name. (An argument of its own, not a list in `name`: a field has one type, and tests of courses read `name` as text.)
- `facts.gather(subsets = ["mounts"])`: each mount gains `options`, a list such as `["rw", "nosuid"]`, on the BSDs too: there it is what `mount` prints, with `ro` for `read-only`, and `rw` without it.

## 3. Templates (B-25)

`template.render(src = "templates/app.conf.tmpl", **data)` reads a file of the project, as scripts have it. A module's own files are found from the module.

New functions, with Sprig's names and argument order where Sprig has them, so that what people know applies:

| For | Functions |
| --- | --- |
| Text | `lower`, `upper`, `trim`, `trimPrefix`, `trimSuffix`, `replace`, `contains`, `hasPrefix`, `hasSuffix`, `splitList`, `join`, `indent`, `nindent`, `quote`, `repeat` |
| Values | `default`, `ternary`, `empty`, `hasKey`, `keys` (sorted), `list`, `add`, `sub`, `mul`, `div`, `mod` |
| Output formats | `toJson`, `toYaml`, `shquote` (one word for `sh`), `iniquote` |

- Go's templates already visit the keys of a map in order, so the same data gives the same text.
- Left out, because a course sees no clock, randomness or environment: `now`, `rand*`, `uuidv4`, `gen*`, `env`, `getHostByName`.
- They are written here, not taken from Sprig: that library brings a dozen modules, cryptography among them, for functions that are a line each.
- In simulate, a template that uses one of them on data with an `Unknown` gives an `Unknown`: a function could break the mark of its place, or take it for the value.
- A missing key stays an error, for `default` too; `hasKey . "k"` and `index . "k"` ask for one that may be missing.
- `repeat`, `indent` and `replace` count against the limit on output before they build their result.
- With a secret among the data, the result is a secret, as today. The functions run when it is used; before that they are only checked against a placeholder.

## 4. `@std` modules (B-16)

| Module | Functions |
| --- | --- |
| `@std//net.star` | `contains(net, address)`, `host(net, n)`, `netmask(net)`, `prefix(net)`, `is_ipv4`, `is_ipv6` |
| `@std//version.star` | `compare(a, b)`, `at_least(a, b)`, for the versions that software reports |
| `@std//path.star` | `join`, `dirname`, `basename`, `is_absolute` |

No `text.star`: `re`, `file.line`, `file.block` and `file.replace` do its work since 0.9.0. The modules are Starlark, with tests of their own, like `@std//dicts.star`; `net` calls a builtin of the engine to read addresses.

## 5. `recurse` in `file.attrs` (B-14)

```python
file.attrs(h, path = "/srv/www", owner = "www", group = "www", mode = "0640", dir_mode = "0750", recurse = True)
```

- `mode` is for files and `dir_mode` for directories, so that no `X` is needed. Without `dir_mode`, directories keep their mode.
- Symbolic links are neither followed nor changed. Other file systems below the path are not entered.
- Only what differs is changed. The diff gives how many paths differ and the first 20.
- `/` and the directories directly below it are refused, by whatever path they are named.
- A file with another name (a hard link), in a tree where another account can write, is refused: it could be `/etc/shadow`, which a `chown` would give away. In a tree of root alone it is changed like any other.
- In simulate, an owner that does not exist yet counts as a difference.
- **Threat:** while root walks a tree, its owner swaps a directory for a link to `/etc`. As in `file.absent`, root first takes the directories over from the top, then sets modes and owners, then hands them back from the bottom. Meanwhile others can still read the tree, but not write in it. A rename that was allowed just before a directory was closed can still land after it (seen on FreeBSD's UFS), and bring a directory that is open: so the takeover repeats until it finds none, and root never enters a directory that is not its own and closed; one that comes even later ends the call as `concurrent_modification`. A failure hands the tree back as it was. Only a call that is killed (power, `kill -9`) leaves directories with root, not writable by others; a second run repairs them if it gives `owner` and `dir_mode`. Only trees that need a change are taken over.

## 6. Ways into hosts from fleet plugins (B-9)

A fleet plugin may give a host `jump`, `password` and `become_password`.

- `jump` names a host of the fleet, from any source.
- The two passwords are **references**, such as `vault:kv/hosts/web-01#password`, which sidera resolves as it does those of `fleet.star`. A plugin that sends anything else fails the run: a value would pass through the plugin's protocol and its logs.
- The plugin decides which reference is sent to which host. A plugin that is taken over could send any secret the project can read to a host it controls, so `sources.NAME.secrets` in `sidera.yaml` lists the prefixes of the references it may give. The default is none. An entry matches whole names (`vault:kv/hosts` does not allow `vault:kv/hosts-admin`), and a reference with `..`, `%` or `\\` is refused. The setting is the engine's: the plugin does not see it, and one that declares a setting `secrets` for its source is refused.
- No error repeats what the plugin sent, because it could be a password.
- What stays: a plugin can put its host in a group of `fleet.star` that has a password, and the host then gets it. The manual says so.
- The protocol gains fields, and stays compatible: a plugin that does not know them keeps working.

## 7. Tests

Each item has unit tests, mocks for `course test`, preflight and simulate (`Unknown` arguments included), and a lab case on every system where it runs a scriptlet. Fuzz targets: the template functions, `net` and `version`. The CIS courses of the library move to `as_user` and to lists of packages, and a second run must still change nothing.

## 8. Order

1. `as_user`, `masked`, lists of packages, mount options.
2. Templates and `@std` modules.
3. `recurse`.
4. Fleet plugins, with the LXD plugin as the first user of `jump`.

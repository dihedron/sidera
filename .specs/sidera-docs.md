# sidera: release documents

**Status:** approved 2026-12-24 (the answers to §8). Requirement: `AGENTS.md` rule 12, plan M10, backlog B-30. Requested on 2026-12-24: the Aldine ("aldus") theme, made into a theme of sidera's own in its navy, with the one-colour sidera logo, and a document for each module of the library.

## 1. The manuals

One manual per component (2026-12-24, at the user's request: it replaces the eight guides first planned). What rule 12 asks for, setup, operation and architecture and design, are parts of each manual.

**The sidera Manual** (`docs/manual.adoc`), attached to every release as `sidera-manual-<version>.pdf`:

| Part | For | Answers |
| :--- | :--- | :--- |
| I. Setup | whoever installs it | What a release holds, checking it (checksums, signature), installing on Linux, macOS and Windows (archive, `.deb`, `.rpm`, `.apk`), shell completion, a first project, plugins, building from source, upgrading and removing |
| II. Operation | whoever runs courses | Projects and their files, the fleet (files, sources, selection, `fleet show`), courses (`apply`, `simulate`, `preflight`, `test`), secrets, SSH (keys, host keys, jump hosts, become), leases, timeouts and budgets, events and output, the logbook, modules from Git, exit codes, errors and troubleshooting; the reference of commands and settings |
| III. Language | whoever writes courses | The Starlark dialect, `main` and `PARAMS`, operations and their results, `spawn`, `join` and `attempt`, Unknown and `is_known`, `load` and modules, builtins, mocks and asserts; the reference of every operation of `std` (generated) |
| IV. Plugin development | whoever writes a plugin | The model (the engine owns SSH; the Executor callback), the SDK, operations, check and apply, `known_after_apply`, `project_file`, secrets, fleet sources (with `unreachable`), the manifest and `sidera.lock`, `sdktest`, releasing and signing |
| V. Architecture and design | whoever reads the code | The packages, a run from command line to logbook, the scheduler and the durability interface, the runtime, remote execution and `srlib`, the plugin protocol, the threat model |

Appendices: the environment, the exit codes, and the glossary (spec §13, Names).

**The sidera-lxd-plugin Manual**, attached to every release of the plugin as `sidera-lxd-plugin-manual-<version>.pdf` (B-30): parts Setup, Operation (every operation, the fleet source, remote LXD) and Architecture and design.

**One manual per module** of sidera-module-library (`<module>/manual.adoc`: `cis/ubuntu-24.04`, `cis/rocky-9`, `iam`, `openbao`, `patroni`, and every later one), attached to the library's releases as `sidera-module-<module>-manual-<version>.pdf`: what it does, what it needs on the fleet, its settings, its functions, a worked course, its tests, and its limits. A new module is not done without its manual.

Every manual stands alone: a reader never needs `.specs/`, which stays the developers' design. Out of scope: an HTML site, translations, the Go API beyond its packages.

## 2. Toolchain

- AsciiDoc, set as tagged PDF (PDF/UA-1) by [aldvs](https://github.com/dihedron/aldvs) at a pinned version (v0.21.0 today), installed with `go install` into `build/tools` by `docs/build.sh`, as raphael does: Go is the only requirement, no docker, no LaTeX. Mermaid diagrams are `[mermaid]` blocks. Tables and diagrams too wide for a portrait page go in landscape sections (rule 12).
- One master per manual (`docs/manual.adoc`, `<module>/manual.adoc`), one file per chapter (`docs/manual/NN-name.adoc`), shared parts in `docs/common/`.
- Rule 12 said "from Markdown sources"; aldvs reads AsciiDoc, so rule 12 reads "from AsciiDoc (or Markdown) sources" in the three repositories.

## 3. Look

- A theme of its own, **`sidera`**, derived from the Aldine theme of the aldvs manual (`docs/manual/theme` in aldvs), as raphael has it: A4 pages, 25 mm side margins, 11pt Cardo (SIL OFL 1.1, with its licence and `SHA256SUMS`, checked by the pack), black ink, and **sidera's navy, `#141B3C`, wherever the Aldine theme has its rubric red** (marks, initials, rules of headings, links).
- The theme is one pack in [aldvs-themes](https://github.com/dihedron/aldvs-themes), `sidera-X.Y.Z.zip`, listed in its `themes.json`. The three repositories fetch it with `--theme-dir https://…`, pinned to a version and its SHA-256.
- The logo is in navy alone, without its tile, on a transparent background, and is in the pack: `assets/logo/sidera-solid-navy.svg` on the title page (`docs/common/artwork/logo.png`, 900 px wide), and its drawing for small sizes, `sidera-solid-navy-small.svg`, in the middle of the running head. The page number is at the outer edge and the manual's title is in the middle of the running foot; its version and date are on the title page.

## 4. Kept complete

`docs/docs_test.go` fails when a generated reference is stale, or when a document misses something a user can meet. `go test ./docs -update` rewrites the generated parts.

- **sidera:** the reference of `std` operations (name, arguments with types and defaults, outputs, idempotence, timeouts), generated from the registry. Every command and flag (from go-flags), every `sidera.yaml` setting, every exit code, error kind and environment variable must be named.
- **LXD plugin:** the reference of its operations, generated from its manifest. Every `sources.lxd` setting and every `user.sidera.*` key must be named.
- **Library:** every public function of a module's `.star` files and every field of its settings must be named in the module's manual.

## 5. Build and publication

- `make docs` builds the PDFs into `build/docs/` (goreleaser cleans `dist/`). `make release` builds them with the release tag first. goreleaser attaches them to the release and lists them in the signed `checksums.txt`. A `docs.yml` workflow builds them on every change to `docs/` and attaches them to the run.
- The plugin does the same, with its own `docs/` and the same theme.
- The library gets releases: a tag `vX.Y.Z` builds the module manuals and attaches them with a `checksums.txt`. Its first tag is `v0.1.0`, which is also what `@git//…@v0.1.0` labels in the manuals and READMEs need.
- The work goes in this order. Each step ends in a PR.
  1. The `sidera` theme pack in aldvs-themes, the build, and Part I of the sidera Manual.
  2. Part II, Operation.
  3. Part III, Language.
  4. Part IV, Plugin development.
  5. Part V, Architecture and design, and the appendices.
  6. The plugin's manual.
  7. The module manuals and the library's first release.

## 6. Threat notes

- The build runs aldvs, installed by `go install` at a pinned version: the Go checksum database vouches for it. The fonts are checked by `SHA256SUMS`. A theme fetched over HTTPS is checked by SHA-256 too.
- Examples in the manuals use placeholders (`example.org`, `203.0.113.0/24`, `secret("env:DB_PASSWORD")`), never real hosts, addresses, keys or tokens. `make secrets` covers `docs/`.
- The manuals describe the security model as it is. The threat model of the sidera Manual (Part V) comes from the specs, and is checked against the code at each release.

## 7. Acceptance

- `make docs` in each repository builds its manuals as tagged PDFs (PDF/UA-1), which pass veraPDF as aldvs checks them, with the `sidera` theme and the navy logo.
- `go test ./docs` passes, and fails when an operation, command, setting or module function is added without documentation.
- The releases of sidera (next minor) and of the plugin attach their manuals in the signed checksums; the library's `v0.1.0` attaches the module manuals.
- `make secrets` passes over `docs/`.

## 8. Decisions

Answered on 2026-12-24:

1. AsciiDoc, and rule 12 reworded to "from AsciiDoc (or Markdown) sources".
2. One pack in aldvs-themes, fetched over HTTPS and pinned by SHA-256.
3. Library releases from `v0.1.0`, with the module manuals attached.
4. The logo in navy alone, and a theme named `sidera`, derived from the Aldine one, with that navy instead of the rubric red.
5. One manual per component, with the guides as its parts.

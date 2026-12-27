# Documentation that tools read, and a language server

- **Status:** Approved, 2026-12-27, with the four decisions of section 7. Requested on the same day (backlog B-53)
- **Repositories:** `sidera` (format, check, server), `sidera-module-library` (the documentation of its modules), later a VS Code extension
- **Related specs:** `sidera-operation-marks.md`, `sidera-module-tools.md`, `sidera-preflight.md`, `sidera-docs.md`

## 1. Goal

An operator writes a course in an editor and does not need to read the source of the modules it loads: the editor shows what each function and each operation does, what it takes, what it returns, when it fails and what it changes. That works only if the documentation is complete, so sidera checks that it is.

## 2. The format of the documentation

The docstring that Starlark has already, in the sections that Bazel's tools (Stardoc, buildifier) and Google's Python style use, so that existing editors show it too.

```python
def stop_leader(lx, hosts, s):
    """Cuts the power of the leader, so that another member takes over.

    The machine is stopped as if its power was cut: this is a drill of a
    failure, not a clean switchover. The function then waits, up to two
    minutes, until another member leads.

    Args:
      lx (endpoint): the LXD project of the machines, from connect() of lxd-nodes.
      hosts (list[host]): all the members of the cluster, the stopped ones too.
      s (struct): the settings of the cluster, of which only scope counts.

    Returns:
      dict: "stopped", the name of the machine that was stopped, and "leader",
      the member that leads now, or "simulated" in a simulation.

    Fails:
      When the cluster would lose its majority, and changes nothing.
      When no other member leads after two minutes; the machine stays stopped.

    Example:
      stop_leader(connect(struct(project = "shop")), members, struct(scope = "pg"))
    """
```

- The first sentence stands alone: lists and completion show it. A blank line, then what it does, in the order it does it, and what a reader would not expect.
- `Args`: each parameter, with its type in parentheses, in the words of `sidera operation show` (`string`, `int`, `bool`, `list[T]`, `map[string, T]`, `path`, `secret`) and those that only a course has: `host`, `hostset`, `endpoint`, `struct`, `dict`, `tuple`, `function`, `result`, `error`, `outcome`, `perhost`, `future`, `match`, `call`, `fleet`, `ctx`, `any`, or a record's name. The default is in the signature and is not repeated.
- `Returns`: the type, then every key of a dictionary or field of a struct. Left out when nothing is returned.
- `Fails`: when, and what is changed by then. Left out when only a wrong argument can fail.
- `Example`: a call, for public functions with more than two parameters.
- A course's `main` has no `Args`: its parameters are in `PARAMS`, each with `doc`. Its `Returns` says what the run prints at the end.
- A module's docstring says what it is for, on which systems, and with which functions to start.
- A constant is documented by the comment above it.
- A private function has at least the first sentence; `Args` and `Returns` when its name and those of its parameters do not tell.

**In the body**, a comment above each operation, or each group that does one thing, says why it is there and what it leaves on the host. What the operation is called and takes is in the line below, and is not repeated.

**What a function runs is not written, but computed:** sidera follows the names, as for `course show`, and gives the operations that a function may run with their marks. It cannot go stale.

**Operations.** `Doc` of an operation takes paragraphs after its first sentence: what it checks, what it leaves alone, what it needs on the host, its error kinds, and an example. `operation list` shows the first sentence, `operation show` and the manual all of it.

**Builtins** (`parallel`, `retry`, `struct`, `ctx`...) are documented in one file embedded in the binary, in the same format. The manual's reference of them is generated from it.

## 3. The check

- `sidera module show FILE` prints the functions of a module with their documentation and what they may run; `-o json` gives it as data, for the language server's tests, the manuals and other tools.
- `sidera module show --strict FILE...` fails when a public function, a parameter, a setting, a result, a public constant or the module has no documentation, a private function has no docstring, `Args` names a parameter that is not there, or a section is malformed. It parses the files, and runs nothing. The library runs it in `make check`.
- A test of sidera does the same for the std operations, the builtins and `@std`.
- Each module's manual gets its reference of functions generated from the source, instead of written twice.

## 4. The language server

`sidera lsp` speaks the Language Server Protocol on its standard input and output: one more process command, next to `version`, `completion` and `serve`. It is the same binary, so it knows exactly the language and the versions that will run the course.

| Feature | Of what |
| --- | --- |
| Hover | Functions, operations with their marks, builtins, parameters, constants, fields of `ctx` and of an operation's output |
| Completion | Names in scope, operations of a namespace, keyword arguments with their types and defaults, values of an enum, labels in `load`, names that a module offers |
| Signature help | While a call is written |
| Go to definition, references, symbols | In the project and in the modules it loads, those from Git included |
| Diagnostics | Those of `course preflight`, on the text as it is in the editor, but for what only running the top level of a module shows |
| Highlighting | Semantic tokens: operations by mark, hosts, secrets, builtins, futures |
| Formatting | Not in the first version: `buildifier` does it |

**Imported modules.** `//` from the project, `@std//` from the binary, `@git//` from `vendor/` or the cache, at the commit that `sidera.lock` pins, and `@op//` from the manifests of the pinned plugins. What is not there is a diagnostic that names the command that gets it. The server fetches nothing by itself.

**Basic colours** come from a grammar in the editor's extension, since an editor colours a file before a server answers. A small VS Code extension, in a repository of its own, has the grammar and starts `sidera lsp`; other editors (Neovim, Helix, Emacs, JetBrains with a plugin) need a line of configuration, which the manual gives.

## 5. Threat model

| Threat | Answer |
| --- | --- |
| Opening somebody's project in an editor runs their code | The server parses modules, and never executes them, not even their top level. A plugin starts only if it is installed already, which a person did, and matches the hash in `sidera.lock`; it gives its manifest and gets no settings. VS Code starts the server in trusted folders only |
| A project makes the server read files outside of it | The loader's rule: paths stay inside the project, and links that lead out are refused |
| A secret appears in a hover | The server resolves no reference: it shows the reference |
| A file made to hang the editor | Limits on the size of a file and on the depth of a tree, a deadline for each request, and fuzz targets for the docstrings and the messages |
| Documentation of a module from Git carries links or HTML | It is shown as Markdown with HTML escaped, and command links are off |

## 6. Steps

1. The format, its parser, `module show` with functions, and `--strict`: done, for 0.17.0.
2. The documentation: std operations, builtins and `@std` in sidera (done, for 0.17.0); the modules of the library, one pull request for a group of modules.
3. `sidera lsp`: diagnostics, hover, completion, signature help, definitions, references, symbols and semantic tokens: done, after 0.18.0.
4. The VS Code extension.

The comments of sidera's own Go code do not wait for this: every function that is not trivial gets one, private ones too, and `AGENTS.md` of both repositories gets the rule.

## 7. Decisions taken

1. The format of section 2: the docstring sections of Bazel and Google.
2. `--strict` fails the library's `make check`, so that a module without complete documentation is not merged.
3. The language server is a command of sidera, `sidera lsp`, and never executes the code it shows.
4. VS Code is the first editor with an extension.

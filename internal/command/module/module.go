// Package module is the module object of the command line
// (.specs/sidera-git-modules.md §6): sidera module lock | vendor | list | show.
package module

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/dihedron/sidera/internal/config"
	"github.com/dihedron/sidera/internal/exitcode"
	"github.com/dihedron/sidera/internal/lang"
	"github.com/dihedron/sidera/internal/module"
	"github.com/dihedron/sidera/internal/plugin"
	"github.com/dihedron/sidera/internal/std"
	"github.com/dihedron/sidera/pkg/semver"
)

// Stdout and Stderr are where the commands print; tests replace them.
var (
	Stdout io.Writer = os.Stdout
	Stderr io.Writer = os.Stderr
)

// Module groups the verbs on modules from Git.
type Module struct {
	Lock   Lock   `command:"lock" description:"Pin in sidera.lock the modules from Git that the project loads"`
	Vendor Vendor `command:"vendor" description:"Copy the pinned modules into vendor/modules, for offline runs"`
	List   List   `command:"list" description:"List the pinned modules and whether their files are here and match"`
	Show   Show   `command:"show" description:"Show what a module needs and provides, its documentation, and what each of its functions may do"`
}

// open makes the store of the project of the current directory.
func open(offline bool) (*module.Store, error) {
	root, err := plugin.Root(".")
	if err != nil {
		return nil, exitcode.With(exitcode.Usage, err)
	}
	return openIn(root, offline)
}

// openIn makes the store of the project at root.
func openIn(root string, offline bool) (*module.Store, error) {
	cfg, err := config.Load(root)
	if err != nil {
		return nil, exitcode.With(exitcode.Usage, err)
	}
	s, err := module.Open(root, cfg, offline, nil)
	if err == nil {
		hook(s)
	}
	return s, err
}

// hook lets tests serve repositories from file:// URLs.
var hook = func(*module.Store) {}

// Lock pins modules.
type Lock struct {
	Update bool `long:"update" description:"Resolve the refs again and replace their pins: of the repositories named, or of all"`
	Prune  bool `long:"prune" description:"Remove the pins that no label uses any more"`
	Args   struct {
		Repos []string `positional-arg-name:"REPO" description:"HOST/OWNER/REPO to update (with --update)"`
	} `positional-args:"yes"`
}

// Execute pins what is not pinned, and what the flags ask for.
func (c *Lock) Execute([]string) error {
	if len(c.Args.Repos) > 0 && !c.Update {
		return exitcode.With(exitcode.Usage, errors.New("repositories are named with --update only"))
	}
	s, err := open(false)
	if err != nil {
		return err
	}
	ctx := context.Background()
	plugins, err := plugin.Open(ctx, plugin.Options{Root: s.Root, Manifests: true, Warn: func(msg string) { _, _ = fmt.Fprintln(Stderr, "warning: "+msg) }})
	if err != nil {
		return exitcode.With(exitcode.Usage, err)
	}
	defer plugins.Close()
	return s.Relock(ctx, module.LockOptions{
		Update: c.Update, Repos: c.Args.Repos, Prune: c.Prune, Out: Stdout, Warn: Stderr,
		Versions: plugins.Versions(),
	})
}

// Vendor copies the pinned modules into the project.
type Vendor struct {
	Prune bool `long:"prune" description:"Remove the vendored copies that sidera.lock no longer pins"`
}

// Execute vendors every pin.
func (c *Vendor) Execute([]string) error {
	s, err := open(false)
	if err != nil {
		return err
	}
	for _, p := range s.Lock.Modules {
		if err := s.Vendor(context.Background(), p); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(Stdout, "vendored %s %s in %s\n", p.Repo, p.Ref, module.Rel(module.VendorDir, p)); err != nil {
			return err
		}
	}
	if c.Prune {
		return s.Prune(Stdout)
	}
	return nil
}

// List shows the pins.
type List struct{}

// Execute prints one row per pin.
func (c *List) Execute([]string) error {
	s, err := open(true)
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(Stdout, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "REPO\tREF\tCOMMIT\tSTATE")
	for _, p := range s.Lock.Modules {
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", p.Repo, p.Ref, p.Commit[:12], s.State(p))
	}
	return w.Flush()
}

// Show prints what a module says of itself: its REQUIRES, its TOOLS, its
// documentation and what it may do (.specs/sidera-versions.md §3.1,
// .specs/sidera-module-tools.md §2, .specs/sidera-language-server.md §3).
type Show struct {
	Output  string `long:"output" short:"o" description:"Rendering: plain or json" default:"plain" choice:"plain" choice:"json"`
	Offline bool   `long:"offline" description:"Fetch no module from Git: use the vendored copies and the cache only"`
	Strict  bool   `long:"strict" description:"Show nothing: check that the documentation of each module is complete, and fail if it is not"`
	Args    struct {
		Modules []string `positional-arg-name:"MODULE" required:"1" description:"A file of the project, or a label @git//HOST/OWNER/REPO:PATH@REF pinned in sidera.lock; several with --strict only"`
	} `positional-args:"yes"`
}

// Execute reads all of it from the module's source, without running it.
func (c *Show) Execute([]string) error {
	if c.Strict {
		return c.strict()
	}
	if len(c.Args.Modules) != 1 {
		return exitcode.With(exitcode.Usage, errors.New("one module at a time, except with --strict"))
	}
	name := c.Args.Modules[0]
	l, label, err := c.find(name)
	if err != nil {
		return exitcode.With(exitcode.Usage, err)
	}
	defer func() { _ = l.Close() }()
	src, err := l.Source(label)
	if err != nil {
		return exitcode.With(exitcode.Usage, err)
	}
	t, err := lang.ReadTools(name, src)
	if err != nil {
		return exitcode.With(exitcode.Usage, err)
	}
	if t == nil {
		t = &lang.Tools{}
	}
	r, err := lang.ReadRequires(name, src)
	if err != nil {
		return exitcode.With(exitcode.Usage, err)
	}
	if r == nil {
		r = &lang.Requires{Plugins: map[string]semver.Range{}, Modules: map[string]semver.Range{}}
	}
	doc, _, err := lang.ReadDocs(name, src)
	if err != nil {
		return exitcode.With(exitcode.Usage, err)
	}
	uses, err := operations(l, label, src, doc)
	if err != nil {
		return exitcode.With(exitcode.Usage, err)
	}
	if c.Output == "json" {
		e := json.NewEncoder(Stdout)
		e.SetEscapeHTML(false) // ranges hold < and >
		e.SetIndent("", "  ")
		return e.Encode(map[string]any{"module": name, "requires": r, "tools": orEmpty(t), "operations": uses, "documentation": doc})
	}
	w := tabwriter.NewWriter(Stdout, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintf(w, "module\t%s\nsidera\t%s\n", name, cmp.Or(r.Sidera.String(), "-"))
	for _, m := range []map[string]semver.Range{r.Plugins, r.Modules} {
		for _, n := range slices.Sorted(maps.Keys(m)) {
			_, _ = fmt.Fprintf(w, "%s\t%s\n", n, m[n])
		}
	}
	for _, row := range []struct {
		name  string
		names []string
	}{{"required", t.Required}, {"optional", t.Optional}, {"provides", t.Provides}, {"packages", t.Packages}} {
		v := strings.Join(row.names, " ")
		if v == "" {
			v = "-"
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\n", row.name, v)
	}
	_, _ = fmt.Fprintf(w, "effects\t%s\n", lang.Summary(uses, true))
	if err := w.Flush(); err != nil {
		return err
	}
	return printDocs(doc)
}

// strict checks the documentation of every module named. It reads the files
// only: no plugin starts, and nothing is fetched but a module from Git that is
// named and is not here.
func (c *Show) strict() error {
	if c.Output == "json" {
		return exitcode.With(exitcode.Usage, errors.New("--strict has no JSON output"))
	}
	found := 0
	for _, name := range c.Args.Modules {
		l, label, err := c.find(name)
		if err != nil {
			return exitcode.With(exitcode.Usage, err)
		}
		src, err := l.Source(label)
		_ = l.Close() // it was only read
		if err != nil {
			return exitcode.With(exitcode.Usage, err)
		}
		_, problems, err := lang.ReadDocs(name, src)
		if err != nil {
			return exitcode.With(exitcode.Usage, err)
		}
		for _, p := range problems {
			if _, err := fmt.Fprintf(Stdout, "%s:%d: %s\n", name, p.Line, p.Text); err != nil {
				return err
			}
		}
		found += len(problems)
	}
	if found > 0 {
		return fmt.Errorf("the documentation has %d problem(s)", found)
	}
	_, err := fmt.Fprintf(Stdout, "documentation complete: %d module(s)\n", len(c.Args.Modules))
	return err
}

// find makes a loader for the project that has the module name, a file or a
// label of a module from Git, and gives the label of the module in it.
func (c *Show) find(name string) (*lang.Loader, string, error) {
	dir, label := ".", name
	if !strings.HasPrefix(name, lang.GitPrefix) {
		dir, label = filepath.Dir(name), ""
	}
	root, err := plugin.Root(dir)
	if err != nil {
		return nil, "", err
	}
	l, err := lang.NewLoader(lang.LoaderOptions{Root: root, Git: func(repo, ref string) (string, error) {
		s, err := openIn(root, c.Offline)
		if err != nil {
			return "", err
		}
		return s.Dir(context.Background(), repo, ref)
	}})
	if err != nil {
		return nil, "", err
	}
	if label == "" {
		if label, err = l.Label(name); err != nil {
			_ = l.Close() // the first error is the one to tell
			return nil, "", err
		}
	}
	return l, label, nil
}

// operations lists what the source of a module may do, and adds to doc what
// each function may run. The plugins of the project say what their operations
// do; when they do not start, a warning says why, and their operations are
// listed as unknown.
func operations(l *lang.Loader, label string, src []byte, doc *lang.ModuleDoc) ([]lang.Use, error) {
	ctx := context.Background()
	set, err := plugin.Open(ctx, plugin.Options{Root: l.Dir(), Manifests: true, AnyVersion: true})
	if err != nil {
		_, _ = fmt.Fprintf(Stderr, "warning: the project's plugins do not start, so their operations are unknown: %v\n", err)
		if set, err = plugin.Embed(ctx, std.Plugin(std.Env{}), plugin.Options{Manifests: true}); err != nil {
			return nil, err
		}
	}
	defer set.Close()
	uses, err := lang.Uses(label, src, set.Registry)
	if err != nil {
		return nil, err
	}
	if uses == nil {
		uses = []lang.Use{} // JSON gives a list, never null
	}
	by, err := lang.FunctionUses(label, l.Source, set.Registry)
	if err != nil {
		return nil, err
	}
	for i := range doc.Functions {
		f := &doc.Functions[i]
		f.Operations = append(f.Operations, by[f.Name]...)
	}
	return uses, nil
}

// printDocs prints the documentation as the source has it, with what each
// function may run.
func printDocs(d *lang.ModuleDoc) error {
	var b strings.Builder
	if d.Text != "" {
		b.WriteString("\n" + d.Text + "\n")
	}
	for _, part := range []struct {
		title  string
		values []lang.ValueDoc
	}{{"Parameters", d.Params}, {"Constants", d.Constants}} {
		if len(part.values) == 0 {
			continue
		}
		b.WriteString("\n" + part.title + ":\n")
		for _, v := range part.values {
			b.WriteString("  " + v.Name)
			if v.Type != "" {
				b.WriteString(" (" + v.Type + ")")
			}
			if v.Default != "" {
				b.WriteString(" = " + v.Default)
			}
			if v.Doc != "" {
				b.WriteString(": " + v.Doc)
			}
			b.WriteString("\n")
		}
	}
	for _, f := range d.Functions {
		b.WriteString("\n" + f.Signature + "\n")
		if f.Text != "" {
			b.WriteString("    " + strings.ReplaceAll(strings.ReplaceAll(f.Text, "\n", "\n    "), "\n    \n", "\n\n") + "\n\n")
		}
		b.WriteString("    " + lang.Summary(f.Operations, true) + "\n")
	}
	_, err := io.WriteString(Stdout, b.String())
	return err
}

// orEmpty gives JSON lists, never null.
func orEmpty(t *lang.Tools) *lang.Tools {
	fix := func(l []string) []string {
		if l == nil {
			return []string{}
		}
		return l
	}
	return &lang.Tools{Required: fix(t.Required), Optional: fix(t.Optional), Provides: fix(t.Provides), Packages: fix(t.Packages)}
}

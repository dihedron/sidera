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
	Show   Show   `command:"show" description:"Show what a module needs and provides, its REQUIRES and its TOOLS, and what it may do"`
}

// open makes the store of the project of the current directory.
func open(offline bool) (*module.Store, error) {
	root, err := plugin.Root(".")
	if err != nil {
		return nil, exitcode.With(exitcode.Usage, err)
	}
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

// Show prints the REQUIRES and the TOOLS of a module, and what it may do
// (.specs/sidera-versions.md §3.1, .specs/sidera-module-tools.md §2).
type Show struct {
	Output  string `long:"output" short:"o" description:"Rendering: plain or json" default:"plain" choice:"plain" choice:"json"`
	Offline bool   `long:"offline" description:"Fetch no module from Git: use the vendored copies and the cache only"`
	Args    struct {
		Module string `positional-arg-name:"MODULE" required:"yes" description:"A file of the project, or a label @git//HOST/OWNER/REPO:PATH@REF pinned in sidera.lock"`
	} `positional-args:"yes"`
}

// Execute reads all of it from the module's source, without running it.
func (c *Show) Execute([]string) error {
	file := c.Args.Module
	if strings.HasPrefix(file, lang.GitPrefix) {
		gl, err := lang.ParseGit(file)
		if err != nil {
			return exitcode.With(exitcode.Usage, err)
		}
		s, err := open(c.Offline)
		if err != nil {
			return err
		}
		dir, err := s.Dir(context.Background(), gl.Repo, gl.Ref)
		if err != nil {
			return err
		}
		file = filepath.Join(s.Root, filepath.FromSlash(dir), filepath.FromSlash(gl.Path))
	}
	src, err := os.ReadFile(file) //nolint:gosec // the file the user names, or a module pinned in sidera.lock
	if err != nil {
		return exitcode.With(exitcode.Usage, err)
	}
	t, err := lang.ReadTools(c.Args.Module, src)
	if err != nil {
		return exitcode.With(exitcode.Usage, err)
	}
	if t == nil {
		t = &lang.Tools{}
	}
	r, err := lang.ReadRequires(c.Args.Module, src)
	if err != nil {
		return exitcode.With(exitcode.Usage, err)
	}
	if r == nil {
		r = &lang.Requires{Plugins: map[string]semver.Range{}, Modules: map[string]semver.Range{}}
	}
	uses, err := operations(file, c.Args.Module, src)
	if err != nil {
		return exitcode.With(exitcode.Usage, err)
	}
	if c.Output == "json" {
		e := json.NewEncoder(Stdout)
		e.SetEscapeHTML(false) // ranges hold < and >
		e.SetIndent("", "  ")
		return e.Encode(map[string]any{"module": c.Args.Module, "requires": r, "tools": orEmpty(t), "operations": uses})
	}
	w := tabwriter.NewWriter(Stdout, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintf(w, "module\t%s\nsidera\t%s\n", c.Args.Module, cmp.Or(r.Sidera.String(), "-"))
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
	return w.Flush()
}

// operations lists what the source of a module may do. The plugins of the
// project that holds file say what their operations do; when they do not
// start, a warning says why, and their operations are listed as unknown.
func operations(file, label string, src []byte) ([]lang.Use, error) {
	ctx := context.Background()
	root, err := plugin.Root(filepath.Dir(file))
	if err != nil {
		return nil, err
	}
	set, err := plugin.Open(ctx, plugin.Options{Root: root, Manifests: true, AnyVersion: true})
	if err != nil {
		_, _ = fmt.Fprintf(Stderr, "warning: the project's plugins do not start, so their operations are unknown: %v\n", err)
		if set, err = plugin.Embed(ctx, std.Plugin(std.Env{}), plugin.Options{Manifests: true}); err != nil {
			return nil, err
		}
	}
	defer set.Close()
	uses, err := lang.Uses(label, src, set.Registry)
	if uses == nil {
		uses = []lang.Use{} // JSON gives a list, never null
	}
	return uses, err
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

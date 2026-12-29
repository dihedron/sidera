// Package plugin is the plugin object of the command line (spec §9, §13):
// sidera plugin install | lock | list.
package plugin

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/dihedron/sidera/internal/exitcode"
	"github.com/dihedron/sidera/internal/lang"
	"github.com/dihedron/sidera/internal/plugin"
)

// Stdout is where the commands print; tests replace it.
var Stdout io.Writer = os.Stdout

// packages is where the packages of the operating system put plugins; tests
// have one of their own.
var packages = plugin.PackagesDir

// Plugin groups the verbs on plugins.
type Plugin struct {
	Install Install `command:"install" description:"Install a plugin from its package or its binary and pin it in sidera.lock"`
	Lock    Lock    `command:"lock" description:"Pin installed plugins in sidera.lock for this platform"`
	List    List    `command:"list" description:"List the plugins of the project and whether they can start"`
}

// options locate the project of the current directory and the plugins.
func options() (plugin.Options, error) {
	root, err := plugin.Root(".")
	if err != nil {
		return plugin.Options{}, err
	}
	dir, err := plugin.DataDir()
	return plugin.Options{Root: root, DataDir: dir}, err
}

// parse reads NAME@VERSION.
func parse(s string) (plugin.Pin, error) {
	name, version, ok := strings.Cut(s, "@")
	if !ok {
		return plugin.Pin{}, fmt.Errorf("plugin %q: want NAME@VERSION", s)
	}
	return plugin.Pin{Name: name, Version: version}, plugin.CheckName(name, version)
}

// Install installs a plugin.
type Install struct {
	Args struct {
		Plugin string `positional-arg-name:"NAME[@VERSION]" description:"The plugin and its version, which FILE needs (default: the version of its package)" required:"yes"`
		File   string `positional-arg-name:"FILE" description:"Its binary for this platform; it is run to check it (default: that of its package, in /usr/lib/sidera/plugins)"`
	} `positional-args:"yes"`
}

// Execute installs and pins the plugin.
func (c *Install) Execute([]string) error {
	file := c.Args.File
	p := plugin.Pin{Name: c.Args.Plugin}
	if file != "" || strings.Contains(p.Name, "@") {
		var err error
		if p, err = parse(c.Args.Plugin); err != nil {
			return exitcode.With(exitcode.Usage, err)
		}
	}
	o, err := options()
	if err != nil {
		return err
	}
	if file == "" {
		if p.Version, file, err = plugin.FindPackaged(packages, p.Name, p.Version); err != nil {
			return err
		}
	}
	was, err := plugin.ReadLock(o.Root)
	if err != nil {
		return err
	}
	if err := plugin.Install(context.Background(), o, p.Name, p.Version, file); err != nil {
		return err
	}
	now, err := plugin.ReadLock(o.Root)
	if err != nil {
		return err
	}
	replaced := ""
	if old := was.Find(p.Name); old != nil && old.Version != p.Version {
		replaced = " in place of " + old.Version
	}
	_, err = fmt.Fprintf(Stdout, "installed %s %s and pinned it in %s%s\nsha256 %s\n", p.Name, p.Version, plugin.Lockfile, replaced, now.Find(p.Name).SHA256[plugin.Platform])
	return err
}

// Lock pins installed plugins.
type Lock struct {
	Args struct {
		Plugins []string `positional-arg-name:"NAME@VERSION" description:"Plugins to pin (default: those of the lockfile that are not pinned for this platform)"`
	} `positional-args:"yes"`
}

// Execute pins the plugins and prints the pins it wrote.
func (c *Lock) Execute([]string) error {
	pins := make([]plugin.Pin, len(c.Args.Plugins))
	for i, s := range c.Args.Plugins {
		var err error
		if pins[i], err = parse(s); err != nil {
			return exitcode.With(exitcode.Usage, err)
		}
	}
	o, err := options()
	if err != nil {
		return err
	}
	done, err := plugin.Relock(context.Background(), o, pins)
	if err != nil {
		return err
	}
	var b strings.Builder
	for _, p := range done {
		fmt.Fprintf(&b, "%s %s %s %s\n", p.Name, p.Version, plugin.Platform, p.SHA256[plugin.Platform])
	}
	if len(done) == 0 {
		b.WriteString("nothing to pin\n")
	}
	_, err = io.WriteString(Stdout, b.String())
	return err
}

// List lists the pinned plugins.
type List struct{}

// Execute prints the plugins; it starts none.
func (c *List) Execute([]string) error {
	o, err := options()
	if err != nil {
		return err
	}
	ss, err := plugin.Statuses(o)
	if err != nil {
		return exitcode.With(exitcode.Usage, err)
	}
	backends, sidera, err := manifests(o, ss)
	if err != nil {
		return exitcode.With(exitcode.Usage, err)
	}
	w := tabwriter.NewWriter(Stdout, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "PLUGIN\tVERSION\tSTATE\tSIDERA\tSECRETS\nstd\t-\tbuilt in\t-\tenv, file") // Flush reports errors
	for _, s := range ss {
		if r, ok := sidera[s.Name]; ok && lang.CheckPlugin(s.Name, s.Version, r) != nil {
			s.State = "does not work with this sidera"
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", s.Name, s.Version, s.State, cmp.Or(sidera[s.Name], "-"), cmp.Or(strings.Join(backends[s.Name], ", "), "-"))
	}
	packaged, err := plugin.Packaged(packages)
	if err != nil {
		return err
	}
	for _, p := range packaged {
		if !slices.ContainsFunc(ss, func(s plugin.Status) bool { return s.Name == p.Name && s.Version == p.Version }) {
			_, _ = fmt.Fprintf(w, "%s\t%s\tpackaged\t-\t-\n", p.Name, p.Version)
		}
	}
	return w.Flush()
}

// manifests gives the secret backends of each plugin and the versions of
// sidera it works with; it starts the plugins only when all of them can start.
func manifests(o plugin.Options, ss []plugin.Status) (backends map[string][]string, sidera map[string]string, err error) {
	for _, s := range ss {
		if s.State != "ok" {
			return nil, nil, nil
		}
	}
	o.Manifests, o.AnyVersion = true, true
	set, err := plugin.Open(context.Background(), o)
	if err != nil {
		return nil, nil, err
	}
	defer set.Close()
	sidera = map[string]string{}
	for _, i := range set.Info() {
		sidera[i.Name] = i.Sidera
	}
	out := map[string][]string{}
	for b, p := range set.SecretBackends() {
		out[p] = append(out[p], b)
	}
	for _, bs := range out {
		slices.Sort(bs)
	}
	return out, sidera, nil
}

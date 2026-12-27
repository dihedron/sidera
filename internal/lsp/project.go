package lsp

import (
	"cmp"
	"context"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dihedron/sidera/internal/config"
	"github.com/dihedron/sidera/internal/lang"
	"github.com/dihedron/sidera/internal/module"
	"github.com/dihedron/sidera/internal/plugin"
	"github.com/dihedron/sidera/internal/std"
)

// maxModules is how many modules of a project are looked at, for the labels of
// a load and for references.
const maxModules = 5000

// project is a project that a text of the editor belongs to.
type project struct {
	root    string
	state   string // of the files that it was made from
	loader  *lang.Loader
	store   *module.Store
	editor  *lang.Editor
	fleets  []string          // the labels of its fleet files
	warning string            // why its plugins do not start
	ctx     context.Context   // of the request that is answered
	texts   map[string]string // the texts of the editor, by label
}

// rootOf is the root of the project that a file belongs to: the one that the
// command line finds, or else the folder among those of the editor. A copy of
// another repository is a part of the project that pins it, though it may have
// a sidera.lock of its own.
func rootOf(file string, folders []string) string {
	dir := filepath.Dir(file)
	for _, copies := range []string{module.VendorDir, module.CacheDir} {
		sep := string(filepath.Separator)
		if before, _, ok := strings.Cut(dir+sep, sep+filepath.FromSlash(copies)+sep); ok && before != "" {
			dir = before
		}
	}
	root, err := plugin.Root(dir)
	if err != nil {
		return dir
	}
	for _, f := range []string{plugin.Lockfile, config.File} {
		if _, err := os.Stat(filepath.Join(root, f)); err == nil {
			return root
		}
	}
	best := ""
	for _, f := range folders {
		if rel, err := filepath.Rel(f, dir); err == nil && filepath.IsLocal(rel) && len(f) > len(best) {
			best = f
		}
	}
	return cmp.Or(best, dir)
}

// stateOf tells one state of what a project is made from (its lockfile, its
// configuration, and what is installed of its plugins and modules) from
// another: the project is made again when it changes.
func stateOf(root string) string {
	var b strings.Builder
	files := []string{plugin.Lockfile, config.File, module.CacheDir, module.VendorDir}
	for i, f := range files {
		files[i] = filepath.Join(root, filepath.FromSlash(f))
	}
	if dir, err := plugin.DataDir(); err == nil {
		// a directory for each plugin, with one for each version
		plugins, _ := filepath.Glob(filepath.Join(dir, "*")) // the pattern is good
		files = append(append(files, dir), plugins...)
	}
	for _, f := range files {
		if i, err := os.Stat(f); err == nil {
			fmt.Fprintf(&b, "%s %d %d\n", f, i.Size(), i.ModTime().UnixNano())
		}
	}
	return b.String()
}

// openProject reads the project at root. Its plugins start as far as their
// manifests, if they are installed and match sidera.lock, and end again. A
// project whose plugins do not start has the operations of sidera's own only,
// and a warning.
func openProject(ctx context.Context, root string) (*project, error) {
	p := &project{root: root, state: stateOf(root), texts: map[string]string{}}
	cfg, err := config.Load(root)
	if err != nil {
		return nil, err
	}
	// offline: the server fetches nothing
	if p.store, err = module.Open(root, cfg, true, nil); err != nil {
		return nil, err
	}
	if p.loader, err = lang.NewLoader(lang.LoaderOptions{Root: root, Git: p.store.Git(ctx)}); err != nil {
		return nil, err
	}
	set, err := plugin.Open(ctx, plugin.Options{Root: root, Manifests: true, AnyVersion: true})
	if err != nil {
		p.warning = fmt.Sprintf("the plugins of the project do not start, so their operations are unknown: %v", err)
		if set, err = plugin.Embed(ctx, std.Plugin(std.Env{}), plugin.Options{Manifests: true}); err != nil {
			p.close()
			return nil, err
		}
	}
	p.editor = &lang.Editor{Read: p.read, Tree: p.tree, Reg: set.Registry, Versions: set.Versions(), Fleet: p.isFleet}
	set.Close() // the registry has all that they said
	for _, f := range cfg.Sources(nil) {
		if !filepath.IsAbs(f) {
			f = filepath.Join(root, f)
		}
		if l, err := p.loader.Label(f); err == nil {
			p.fleets = append(p.fleets, l)
		}
	}
	return p, nil
}

// close gives back the root of the project.
func (p *project) close() {
	if p.loader != nil {
		_ = p.loader.Close()
	}
}

// isFleet tells whether a label is that of a fleet file: one of the
// configuration, or one with the usual name.
func (p *project) isFleet(label string) bool {
	return slices.Contains(p.fleets, label) || strings.HasPrefix(label, "//") && path.Base(label) == config.DefaultFleet
}

// read gives a module as it is in the editor, or else on disk.
// It ends with the request: whatever takes long reads many modules.
func (p *project) read(label string) ([]byte, error) {
	if p.ctx != nil && p.ctx.Err() != nil {
		return nil, p.ctx.Err()
	}
	if s, ok := p.texts[label]; ok {
		if len(s) > lang.MaxModuleSize {
			return nil, fmt.Errorf("larger than %d bytes", lang.MaxModuleSize)
		}
		return []byte(s), nil
	}
	return p.loader.Source(label)
}

// tree is the directory of the files that a module names, and whether it is
// one of a module from Git.
func (p *project) tree(label string) (string, bool) {
	if dir, ok := p.loader.FileDir(label); ok {
		return filepath.Join(p.root, filepath.FromSlash(dir)), true
	}
	return p.root, false
}

// label is the label of a file on disk: that of the module from Git it belongs
// to, if it is a copy that sidera.lock pins, or that of the project.
func (p *project) label(file string) (string, error) {
	label, err := p.loader.Label(file)
	if err != nil {
		return "", err
	}
	for _, pin := range p.store.Lock.Modules {
		for _, base := range []string{module.VendorDir, module.CacheDir} {
			if rel, ok := strings.CutPrefix(label, "//"+module.Rel(base, pin)+"/"); ok {
				gl := lang.GitLabel{Repo: pin.Repo, Path: rel, Ref: pin.Ref}.String()
				if _, err := p.loader.Source(gl); err == nil {
					return gl, nil
				}
			}
		}
	}
	return label, nil
}

// file is where the module with a label is on disk; "" for one that is not,
// such as those of @std//.
func (p *project) file(label string) string {
	if rel, ok := strings.CutPrefix(label, "//"); ok {
		return filepath.Join(p.root, filepath.FromSlash(rel))
	}
	if gl, err := lang.ParseGit(label); err == nil {
		if dir, git := p.tree(label); git {
			return filepath.Join(dir, filepath.FromSlash(gl.Path))
		}
	}
	return ""
}

// modules lists the labels of the modules of the project, at most maxModules.
// Hidden directories and the copies of other repositories are left out.
func (p *project) modules() []string {
	var out []string
	_ = filepath.WalkDir(p.root, func(file string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		case d.IsDir():
			if file != p.root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules" || file == filepath.Join(p.root, "vendor")) {
				return fs.SkipDir
			}
		case strings.HasSuffix(d.Name(), ".star"):
			if len(out) == maxModules {
				return fs.SkipAll
			}
			if l, err := p.loader.Label(file); err == nil {
				out = append(out, l)
			}
		}
		return nil
	})
	return out
}

// labels lists what a load may name: the modules of the project but for its
// tests and its fleets, those of @std//, the operation namespaces, and the
// modules of the repositories that sidera.lock pins and that are here.
func (p *project) labels() []string {
	var out []string
	for _, l := range p.modules() {
		if !strings.HasSuffix(l, "_test.star") && !p.isFleet(l) {
			out = append(out, l)
		}
	}
	for _, o := range p.editor.Reg.Operations() {
		if l := "@op//" + o.Desc.GetNamespace(); !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	add := func(files fs.FS, prefix, suffix string) {
		_ = fs.WalkDir(files, ".", func(file string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && strings.HasSuffix(file, ".star") && !strings.HasSuffix(file, "_test.star") && len(out) < maxModules {
				out = append(out, prefix+file+suffix)
			}
			return nil
		})
	}
	add(lang.StdFS(), "@std//", "")
	for _, pin := range p.store.Lock.Modules {
		if dir, err := p.store.Dir(context.Background(), pin.Repo, pin.Ref); err == nil {
			add(os.DirFS(filepath.Join(p.root, filepath.FromSlash(dir))), lang.GitPrefix+pin.Repo+":", "@"+pin.Ref)
		}
	}
	return out
}

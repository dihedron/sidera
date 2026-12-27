package lang

import (
	"errors"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"github.com/dihedron/sidera/internal/exitcode"
	"github.com/dihedron/sidera/pkg/metadata"
	"github.com/dihedron/sidera/pkg/semver"
)

// Which versions of the other parts a module works with, checked before
// anything runs (.specs/sidera-versions.md).

// KindIncompatible is the kind of the error for versions that do not fit.
const KindIncompatible = "incompatible"

// stdPlugin is the plugin built into sidera, whose version is sidera's.
const stdPlugin = "std"

// Requires is the value of REQUIRES: the ranges of versions a module works
// with, of sidera, of plugins by name and of repositories of modules.
type Requires struct {
	Sidera  semver.Range            `json:"sidera"`
	Plugins map[string]semver.Range `json:"plugins"`
	Modules map[string]semver.Range `json:"modules"`
}

func (r *Requires) String() string {
	return fmt.Sprintf("requires(sidera = %q, plugins = %q, modules = %q)", r.Sidera, r.Plugins, r.Modules)
}
func (r *Requires) Type() string          { return "requires" }
func (r *Requires) Freeze()               {}
func (r *Requires) Truth() starlark.Bool  { return true }
func (r *Requires) Hash() (uint32, error) { return 0, errors.New("requires cannot be hashed") }

// Incompatible is the error for versions that do not fit together. It lists
// every problem, not the first.
type Incompatible struct{ Problems []string }

func (e *Incompatible) Error() string {
	return "versions that do not fit together:\n  " + strings.Join(e.Problems, "\n  ")
}

// incompatible is the error for problems, once each: nil without any.
func incompatible(problems []string) error {
	var out []string
	for _, p := range problems {
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return exitcode.With(exitcode.Usage, &Incompatible{out})
}

// JoinIncompatible makes one error of several, with the problems of all that
// are Incompatible; another error comes first, as it is.
func JoinIncompatible(errs ...error) error {
	var all []string
	for _, err := range errs {
		var in *Incompatible
		switch {
		case err == nil:
		case errors.As(err, &in):
			all = append(all, in.Problems...)
		default:
			return err
		}
	}
	return incompatible(all)
}

// Released tells whether this sidera has a version. One made by "go build"
// has none, and satisfies every range.
func Released() bool {
	v, err := semver.ParseVersion(metadata.Version)
	return err == nil && v != semver.Version{}
}

// engineProblem says what is wrong when who works with the versions r of
// sidera; "" when this one is among them.
func engineProblem(who string, r semver.Range) string {
	if !Released() {
		return ""
	}
	v, err := semver.ParseVersion(metadata.Version)
	if err == nil && r.Contains(v) {
		return ""
	}
	return fmt.Sprintf("%s needs sidera %s: this is %s", who, r, metadata.Version)
}

// CheckPlugin checks the range of sidera versions a plugin's manifest
// declares, against this one.
func CheckPlugin(name, version, sidera string) error {
	who := "plugin " + name + " " + version
	if sidera == "" {
		return incompatible([]string{who + " does not say which versions of sidera it works with: it needs a newer version, built for this sidera"})
	}
	r, err := semver.ParseRange(sidera)
	if err != nil {
		return incompatible([]string{fmt.Sprintf("%s: sidera: %v", who, err)})
	}
	if p := engineProblem(who, r); p != "" {
		return incompatible([]string{p})
	}
	return nil
}

var pluginName = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,62}$`)

// builtinRequires is requires(sidera, plugins, modules): the versions that a
// module works with. It has to require something, and its arguments have
// names, so that a line of it reads by itself.
func builtinRequires(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var (
		sidera           starlark.String
		plugins, modules *starlark.Dict
	)
	if len(args) > 0 {
		return nil, fmt.Errorf("%s: arguments are given by name", b.Name())
	}
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "sidera?", &sidera, "plugins?", &plugins, "modules?", &modules); err != nil {
		return nil, err
	}
	r := &Requires{}
	var err error
	if len(kwargs) == 0 {
		return nil, fmt.Errorf("%s: nothing is required", b.Name())
	}
	if hasKwarg(kwargs, "sidera") {
		if r.Sidera, err = semver.ParseRange(string(sidera)); err != nil {
			return nil, fmt.Errorf("%s: sidera: %w", b.Name(), err)
		}
	}
	if r.Plugins, err = ranges(plugins, func(n string) error {
		if !pluginName.MatchString(n) || n == stdPlugin {
			return fmt.Errorf("%q is not the name of a plugin", n)
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("%s: plugins: %w", b.Name(), err)
	}
	if r.Modules, err = ranges(modules, CheckRepo); err != nil {
		return nil, fmt.Errorf("%s: modules: %w", b.Name(), err)
	}
	return r, nil
}

func hasKwarg(kwargs []starlark.Tuple, name string) bool {
	return slices.ContainsFunc(kwargs, func(kv starlark.Tuple) bool { return kv[0] == starlark.String(name) })
}

// ranges reads a dict of names and version ranges; check refuses a name that
// cannot be one.
func ranges(d *starlark.Dict, check func(string) error) (map[string]semver.Range, error) {
	out := map[string]semver.Range{}
	if d == nil {
		return out, nil
	}
	for _, kv := range d.Items() {
		k, ok := kv[0].(starlark.String)
		v, ok2 := kv[1].(starlark.String)
		if !ok || !ok2 {
			return nil, errors.New("want a dict of names and ranges, both strings")
		}
		if err := check(string(k)); err != nil {
			return nil, err
		}
		r, err := semver.ParseRange(string(v))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", string(k), err)
		}
		out[string(k)] = r
	}
	return out, nil
}

// literalRequires tells whether REQUIRES is made of literals only.
func literalRequires(e syntax.Expr) bool { return literalCall(e, "requires") }

// ReadRequires reads the REQUIRES of a module from its source, without
// running it. A module without one gives nil.
func ReadRequires(filename string, src []byte) (*Requires, error) {
	v, pos, err := readGlobal(filename, src, "REQUIRES", "requires", literalRequires)
	if v == nil || err != nil {
		return nil, err
	}
	r, ok := v.(*Requires)
	if !ok {
		return nil, fmt.Errorf("%s: REQUIRES must be made by requires(...), not %s", pos, v.Type())
	}
	return r, nil
}

// Versions are what a project has, to compare the ranges with.
type Versions struct {
	// Plugins are the versions of the pinned plugins, by name.
	Plugins map[string]string
	// PluginOf names the plugin that provides an operation namespace, ""
	// if none does; nil knows of none.
	PluginOf func(namespace string) string
	// Locking is for module lock: a plugin may be installed after the
	// module that needs it, and the project's own files may still lack
	// their declarations.
	Locking bool
}

// Check compares the REQUIRES of one module with what there is, and with
// what it loads. filename is a file of the project or a label from Git; named
// tells that a run starts from it, or that another repository loads it, so
// that it must say which versions of sidera it works with.
func (v Versions) Check(filename string, src []byte, named bool) error {
	loads, err := Loads(filename, src)
	if err != nil {
		return err
	}
	req, err := ReadRequires(filename, src)
	if err != nil {
		return incompatible([]string{err.Error()})
	}
	if req == nil {
		req = &Requires{}
	}
	who := strings.TrimPrefix(filename, GitPrefix)
	must := checkedModule(filename) && (!v.Locking || who != filename)
	var out []string
	add := func(format string, args ...any) { out = append(out, fmt.Sprintf(format, args...)) }

	if !req.Sidera.IsZero() {
		if p := engineProblem(who, req.Sidera); p != "" {
			out = append(out, p)
		}
	} else if named && must {
		add(`%s does not say which versions of sidera it works with: REQUIRES = requires(sidera = "[VERSION,)")`, who)
	}
	for _, n := range slices.Sorted(maps.Keys(req.Plugins)) {
		have, ok := v.Plugins[n]
		if !ok {
			if !v.Locking {
				add("%s needs plugin %s %s: sidera.lock has none", who, n, req.Plugins[n])
			}
			continue
		}
		if pv, err := semver.ParseVersion(have); err != nil || !req.Plugins[n].Contains(pv) {
			add("%s needs plugin %s %s: sidera.lock has %s", who, n, req.Plugins[n], have)
		}
	}
	for _, m := range loads {
		if ns, ok := strings.CutPrefix(m, "@op//"); ok {
			p := ""
			if v.PluginOf != nil {
				p = v.PluginOf(ns)
			}
			if _, ok := req.Plugins[p]; !ok && p != "" && p != stdPlugin && must {
				add("%s loads %s and does not say which versions of plugin %s it works with (REQUIRES)", who, m, p)
			}
			continue
		}
		gl, err := ParseGit(m)
		if err != nil {
			continue // another kind of label, or one that the load refuses
		}
		ref, err := semver.ParseVersion(gl.Ref)
		if err != nil {
			continue // a branch or a commit: nothing to compare
		}
		r, ok := req.Modules[gl.Repo]
		switch {
		case !ok && must:
			add("%s loads %s at %s and does not say which versions of it it works with (REQUIRES)", who, gl.Repo, gl.Ref)
		case ok && !r.Contains(ref):
			add("%s needs %s %s: it loads %s", who, gl.Repo, r, gl.Ref)
		}
	}
	return incompatible(out)
}

// CheckVersions checks the declarations of all that the entry modules in
// files load, from their sources: it runs none of them. A module that cannot
// be read or parsed is left to Load, which says why.
func (l *Loader) CheckVersions(files []string, v Versions) error {
	type item struct {
		label string
		named bool
	}
	var queue []item
	for _, f := range files {
		label, err := l.Label(f)
		if err != nil {
			return err
		}
		queue = append(queue, item{label, true})
	}
	seen := map[item]bool{}
	var errs []error
	for len(queue) > 0 {
		it := queue[0]
		queue = queue[1:]
		if seen[it] {
			continue
		}
		seen[it] = true
		var from *GitLabel
		file, name := strings.TrimPrefix(it.label, "//"), strings.TrimPrefix(it.label, "//")
		if strings.HasPrefix(it.label, GitPrefix) {
			gl, err := ParseGit(it.label)
			if err != nil {
				continue
			}
			dir, err := l.gitDir(gl)
			if err != nil {
				return fmt.Errorf("load %q: %w", it.label, err)
			}
			from, file, name = &gl, path.Join(dir, gl.Path), it.label
		}
		src, err := l.read(file)
		if err != nil {
			continue
		}
		loads, err := Loads(name, src)
		if err != nil {
			continue
		}
		errs = append(errs, v.Check(name, src, it.named))
		for _, m := range loads {
			switch {
			case strings.HasPrefix(m, "//") && from != nil:
				if j, err := from.Join(strings.TrimPrefix(m, "//")); err == nil {
					queue = append(queue, item{j.String(), false})
				}
			case strings.HasPrefix(m, "//"):
				queue = append(queue, item{m, false})
			case strings.HasPrefix(m, GitPrefix):
				gl, err := ParseGit(m)
				queue = append(queue, item{m, err == nil && (from == nil || from.Repo != gl.Repo)})
			}
		}
	}
	return JoinIncompatible(errs...)
}

// unused reports what REQUIRES names and the file does not load, so that the
// declarations stay true. A plugin that serves secrets needs no load.
func (c checker) unused(f *syntax.File, rel string, src []byte) []finding {
	i := slices.IndexFunc(f.Stmts, func(st syntax.Stmt) bool { return assigns(st, "REQUIRES") != nil })
	if i < 0 {
		return nil
	}
	pos, _ := f.Stmts[i].Span()
	req, err := ReadRequires(rel, src)
	if err != nil {
		return []finding{{pos, strings.TrimPrefix(err.Error(), pos.String()+": ")}}
	}
	used := map[string]bool{}
	for _, st := range f.Stmts {
		ld, ok := st.(*syntax.LoadStmt)
		if !ok {
			continue
		}
		if ns, ok := strings.CutPrefix(ld.ModuleName(), "@op//"); ok && c.reg != nil {
			used[c.reg.PluginOf(ns)] = true
		} else if gl, err := ParseGit(ld.ModuleName()); err == nil {
			used[gl.Repo] = true
		}
	}
	var out []finding
	if c.reg != nil {
		for _, p := range c.reg.backends {
			used[p] = true
		}
		for _, n := range slices.Sorted(maps.Keys(req.Plugins)) {
			if !used[n] {
				out = append(out, finding{pos, fmt.Sprintf("REQUIRES names plugin %s, and the file loads nothing of it", n)})
			}
		}
	}
	for _, n := range slices.Sorted(maps.Keys(req.Modules)) {
		if !used[n] {
			out = append(out, finding{pos, fmt.Sprintf("REQUIRES names %s, and the file loads nothing from it", n)})
		}
	}
	return out
}

// assigns gives the value a top-level statement assigns to name, or nil.
func assigns(st syntax.Stmt, name string) syntax.Expr {
	as, ok := st.(*syntax.AssignStmt)
	if !ok {
		return nil
	}
	if id, ok := as.LHS.(*syntax.Ident); !ok || id.Name != name {
		return nil
	}
	return as.RHS
}

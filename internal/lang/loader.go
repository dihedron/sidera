package lang

import (
	"cmp"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
)

// MaxModuleSize caps the source of one module.
const MaxModuleSize = 4 << 20

//go:embed std/*.star
var stdFS embed.FS

// StdFS is the standard library embedded in the binary (@std//).
func StdFS() fs.FS {
	sub, _ := fs.Sub(stdFS, "std") // a constant path that exists
	return sub
}

// fileOptions are the dialect of every module (spec §3): no while, no
// recursion, no reassigned globals; set() and top-level if/for allowed.
var fileOptions = &syntax.FileOptions{Set: true, TopLevelControl: true}

// Ops resolves an operation namespace for load("@op//ns", ...): the names it
// exports. Registry.Ops implements it.
type Ops func(namespace string) (starlark.StringDict, error)

// LoaderOptions configure a Loader.
type LoaderOptions struct {
	// Root is the project root: // paths resolve under it, and nothing
	// outside it can be loaded.
	Root string
	// Std defaults to StdFS().
	Std fs.FS
	// Ops resolves @op// loads; nil means no namespace is available.
	Ops Ops
	// MaxSteps is the step budget of each module's top level.
	MaxSteps uint64
	// Print receives print() at load time; nil discards it.
	Print func(label, msg string)
	// Git gives the project-relative directory of the module repo at ref,
	// checked against sidera.lock; nil refuses @git// loads.
	Git func(repo, ref string) (dir string, err error)
}

// Loader compiles and executes modules, each once, and freezes their
// globals. It is not safe for concurrent use: modules load before the course
// runs.
type Loader struct {
	opts  LoaderOptions
	root  *os.Root
	dir   string
	cache map[string]*module
	stack []string
	order []string
	git   map[string]string            // repo@ref -> its directory in the project
	sums  map[string][sha256.Size]byte // of each module, by label
	tools map[string]*Tools            // a module's file (as positions name it) -> its TOOLS
}

type module struct {
	globals starlark.StringDict
	err     error
}

// NewLoader opens the project root.
func NewLoader(o LoaderOptions) (*Loader, error) {
	dir, err := filepath.Abs(o.Root)
	if err != nil {
		return nil, fmt.Errorf("project root %s: %w", o.Root, err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("project root: %w", err)
	}
	if o.Std == nil {
		o.Std = StdFS()
	}
	if o.MaxSteps == 0 {
		o.MaxSteps = DefaultMaxSteps
	}
	return &Loader{opts: o, root: root, dir: dir, cache: map[string]*module{}, git: map[string]string{}, tools: map[string]*Tools{}, sums: map[string][sha256.Size]byte{}}, nil
}

// Close releases the project root.
func (l *Loader) Close() error { return l.root.Close() }

// Dir is the absolute project root.
func (l *Loader) Dir() string { return l.dir }

// Modules lists the labels loaded so far, in the order they finished.
func (l *Loader) Modules() []string { return append([]string(nil), l.order...) }

// Hashes is the SHA-256 of each module loaded, by label.
func (l *Loader) Hashes() map[string]string {
	out := make(map[string]string, len(l.sums))
	for label, sum := range l.sums {
		out[label] = hex.EncodeToString(sum[:])
	}
	return out
}

// Label turns a path on disk into the label of a project module.
func (l *Loader) Label(file string) (string, error) {
	abs, err := filepath.Abs(file)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(l.dir, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%s is outside the project root %s", file, l.dir)
	}
	return "//" + filepath.ToSlash(rel), nil
}

// Loads lists the modules a source loads, in the order of the file.
func Loads(filename string, src []byte) ([]string, error) {
	f, err := fileOptions.Parse(filename, src, 0)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, st := range f.Stmts {
		if ld, ok := st.(*syntax.LoadStmt); ok {
			out = append(out, ld.ModuleName())
		}
	}
	return out, nil
}

// FileDir is the project-relative directory of the module from Git that
// filename (a position's file) belongs to; ok is false for any other file.
func (l *Loader) FileDir(filename string) (dir string, ok bool) {
	if !strings.HasPrefix(filename, GitPrefix) {
		return "", false
	}
	gl, err := ParseGit(filename)
	if err != nil {
		return "", false
	}
	dir, ok = l.git[gl.Repo+"@"+gl.Ref]
	return dir, ok
}

// Load returns the frozen globals of the module with label.
func (l *Loader) Load(label string) (starlark.StringDict, error) {
	if m, ok := l.cache[label]; ok {
		if m == nil {
			return nil, fmt.Errorf("load cycle: %s -> %s", strings.Join(l.stack, " -> "), label)
		}
		return m.globals, m.err
	}
	l.cache[label] = nil
	l.stack = append(l.stack, label)
	g, err := l.load(label)
	l.stack = l.stack[:len(l.stack)-1]
	l.cache[label] = &module{globals: g, err: err}
	if err == nil {
		l.order = append(l.order, label)
	}
	return g, err
}

// load finds what a label names: the operations of a plugin (@op//), or a
// module, which it runs. Load remembers the result, so each module runs once.
func (l *Loader) load(label string) (starlark.StringDict, error) {
	if ns, ok := strings.CutPrefix(label, "@op//"); ok {
		if !identifier(ns) {
			return nil, fmt.Errorf("load %q: invalid operation namespace", label)
		}
		if l.opts.Ops == nil {
			return nil, fmt.Errorf("load %q: no plugin provides the operation namespace %q", label, ns)
		}
		g, err := l.opts.Ops(ns)
		if err != nil {
			return nil, fmt.Errorf("load %q: %w", label, err)
		}
		g.Freeze()
		return g, nil
	}
	filename, src, err := l.source(label)
	if err != nil {
		return nil, err
	}
	return l.exec(label, filename, src)
}

// Source reads the module that a label names, without running it.
func (l *Loader) Source(label string) ([]byte, error) {
	_, src, err := l.source(label)
	return src, err
}

// source reads the module that a label names: one of another repository
// (@git//), of the standard library (@std//) or of the project (//). filename
// is what the positions in it are given with.
func (l *Loader) source(label string) (filename string, src []byte, err error) {
	switch {
	case strings.HasPrefix(label, GitPrefix):
		gl, err := ParseGit(label)
		if err != nil {
			return "", nil, err
		}
		dir, err := l.gitDir(gl)
		if err != nil {
			return "", nil, fmt.Errorf("load %q: %w", label, err)
		}
		src, err := l.read(path.Join(dir, gl.Path))
		if err != nil {
			return "", nil, fmt.Errorf("load %q: %w", label, err)
		}
		return label, src, nil
	case strings.HasPrefix(label, "@std//"):
		rel, err := modulePath(label, "@std//")
		if err != nil {
			return "", nil, err
		}
		src, err := fs.ReadFile(l.opts.Std, rel)
		if err != nil {
			return "", nil, fmt.Errorf("load %q: no such module in the standard library", label)
		}
		return label, src, nil
	case strings.HasPrefix(label, "//"):
		rel, err := modulePath(label, "//")
		if err != nil {
			return "", nil, err
		}
		src, err := l.read(rel)
		if err != nil {
			return "", nil, fmt.Errorf("load %q: %w", label, err)
		}
		return rel, src, nil
	}
	return "", nil, fmt.Errorf("load %q: a module is //path from the project root, @std//path, @op//namespace or @git//host/repo:path@ref", label)
}

// gitDir is the project-relative directory of gl's repository at its ref.
func (l *Loader) gitDir(gl GitLabel) (string, error) {
	pair := gl.Repo + "@" + gl.Ref
	if dir, ok := l.git[pair]; ok {
		return dir, nil
	}
	if l.opts.Git == nil {
		return "", errors.New("modules from Git are not available here")
	}
	dir, err := l.opts.Git(gl.Repo, gl.Ref)
	if err != nil {
		return "", err
	}
	l.git[pair] = dir
	return dir, nil
}

// modulePath is the path in label after its prefix. It refuses one that is
// not in its shortest form, that leaves the root, or that is not a .star
// file.
func modulePath(label, prefix string) (string, error) {
	rel := strings.TrimPrefix(label, prefix)
	if rel == "" || strings.ContainsAny(rel, "\\\x00") || path.Clean(rel) != rel || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, "../") || rel == ".." {
		return "", fmt.Errorf("load %q: invalid path", label)
	}
	if !strings.HasSuffix(rel, ".star") {
		return "", fmt.Errorf("load %q: modules end in .star", label)
	}
	return rel, nil
}

// read reads a file of the project, of at most MaxModuleSize bytes. The root
// of the loader keeps it inside the project, symbolic links included.
func (l *Loader) read(rel string) ([]byte, error) {
	f, err := l.root.Open(rel)
	if err != nil {
		var pe *fs.PathError
		if errors.As(err, &pe) {
			return nil, pe.Err
		}
		return nil, err
	}
	defer func() { _ = f.Close() }()
	src, err := io.ReadAll(io.LimitReader(f, MaxModuleSize+1))
	if err != nil {
		return nil, err
	}
	if len(src) > MaxModuleSize {
		return nil, fmt.Errorf("larger than %d bytes", MaxModuleSize)
	}
	return src, nil
}

// readFrom reads a file of the project, or of the module from Git that from
// (a position's file) belongs to.
func (l *Loader) readFrom(from, rel string) ([]byte, error) {
	if dir, ok := l.FileDir(from); ok {
		if err := CheckGitPath(rel); err != nil {
			return nil, fmt.Errorf("a module's files are paths in its own tree: %w", err)
		}
		rel = path.Join(dir, rel)
	}
	return l.read(rel)
}

// exec runs a module's top level in its own thread, with its own budget.
func (l *Loader) exec(label, filename string, src []byte) (starlark.StringDict, error) {
	thr := &starlark.Thread{
		Name: "load " + label,
		Load: func(_ *starlark.Thread, module string) (starlark.StringDict, error) {
			module, err := inside(label, module)
			if err != nil {
				return nil, err
			}
			return l.Load(module)
		},
		Print: func(_ *starlark.Thread, msg string) {
			if l.opts.Print != nil {
				l.opts.Print(label, msg)
			}
		},
	}
	thr.SetMaxExecutionSteps(l.opts.MaxSteps)
	thr.SetLocal(localFiles, l.readFrom)
	l.sums[label] = sha256.Sum256(src)
	g, err := starlark.ExecFileOptions(fileOptions, thr, filename, src, Predeclared(label))
	if err != nil {
		return nil, located(err)
	}
	g.Freeze()
	if v, ok := g["TOOLS"]; ok {
		t, ok := v.(*Tools)
		if !ok {
			return nil, fmt.Errorf("%s: TOOLS must be made by tools(...), not %s", label, v.Type())
		}
		l.tools[filename] = t
	}
	return g, nil
}

// inside is the label of what the module label loads as module: inside a
// module from Git, // is the same repository at the same ref.
func inside(label, module string) (string, error) {
	rel, ok := strings.CutPrefix(module, "//")
	if !ok || !strings.HasPrefix(label, GitPrefix) {
		return module, nil
	}
	gl, err := ParseGit(label)
	if err == nil {
		gl, err = gl.Join(rel)
	}
	if err != nil {
		return "", fmt.Errorf("load %q: %w", module, err)
	}
	return gl.String(), nil
}

// ToolsOf is the TOOLS of the module loaded from filename, as positions name
// it; nil when it declares none.
func (l *Loader) ToolsOf(filename string) *Tools { return l.tools[filename] }

// RequiresOf is the REQUIRES of a loaded module; nil when it has none.
func (l *Loader) RequiresOf(label string) *Requires {
	m := l.cache[label]
	if m == nil {
		return nil
	}
	r, _ := m.globals["REQUIRES"].(*Requires)
	return r
}

// Predeclared are the names a module starts with: test files also get mock
// and assert (.specs/sidera-course-test.md §2), and those of @std _net.
func Predeclared(label string) starlark.StringDict {
	d := programBuiltins()
	if strings.HasSuffix(label, "_test.star") {
		d["mock"], d["assert"] = mockModule(), assertModule()
	}
	if strings.HasPrefix(label, "@std//") {
		d["_net"] = netModule()
	}
	return d
}

// Tests lists the tests of a test file: its top-level functions named test_*
// of one parameter, in the order of the file.
func Tests(l *Loader, file string) ([]string, error) {
	label, err := l.Label(file)
	if err != nil {
		return nil, err
	}
	if !strings.HasSuffix(label, "_test.star") {
		return nil, fmt.Errorf("%s: a test file ends in _test.star", label)
	}
	g, err := l.Load(label)
	if err != nil {
		return nil, err
	}
	var fns []*starlark.Function
	for name, v := range g {
		if fn, ok := v.(*starlark.Function); ok && strings.HasPrefix(name, "test_") && fn.NumParams() == 1 && fn.Name() == name {
			fns = append(fns, fn)
		}
	}
	slices.SortFunc(fns, func(a, b *starlark.Function) int { return cmp.Compare(a.Position().Line, b.Position().Line) })
	names := make([]string, len(fns))
	for i, fn := range fns {
		names[i] = fn.Name()
	}
	return names, nil
}

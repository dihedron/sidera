package lang

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"github.com/dihedron/sidera/internal/event"
)

// What a module needs and provides on its hosts (.specs/sidera-module-tools.md).

// KindUndeclared is the error of a module that runs or installs what its
// TOOLS do not declare.
const KindUndeclared = "undeclared"

var (
	toolName    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.+-]{0,127}$`)
	packageName = regexp.MustCompile(`^(\*|[A-Za-z0-9_][A-Za-z0-9_.+:@-]{0,127}\*?)$`)
)

// maxProbe caps the tools facts.tools and the host probe look for at once.
const maxProbe = 64

// Tools is the value of TOOLS: what a module runs beyond the base set, and
// what it installs. A nil *Tools declares nothing.
type Tools struct {
	Required []string `json:"required"`
	Optional []string `json:"optional"`
	Provides []string `json:"provides"` // tools the module brings
	Packages []string `json:"packages"` // packages it installs, a trailing * matches any end
}

func (t *Tools) String() string {
	return fmt.Sprintf("tools(required = %q, optional = %q, provides = provides(packages = %q, tools = %q))", t.Required, t.Optional, t.Packages, t.Provides)
}
func (t *Tools) Type() string          { return "tools" }
func (t *Tools) Freeze()               {}
func (t *Tools) Truth() starlark.Bool  { return true }
func (t *Tools) Hash() (uint32, error) { return 0, errors.New("tools cannot be hashed") }

// runs tells whether a module with these TOOLS may run name.
func (t *Tools) runs(name string, bash bool) bool {
	if shellBase(name, bash) {
		return true
	}
	return t != nil && (slices.Contains(t.Required, name) || slices.Contains(t.Optional, name) || slices.Contains(t.Provides, name))
}

// probes tells whether name may be looked for by facts.tools: a tool the
// module declares as required or optional, or one of the base set.
func (t *Tools) probes(name string) bool {
	return shellBase(name, true) || (t != nil && (slices.Contains(t.Required, name) || slices.Contains(t.Optional, name)))
}

// installs tells whether a module with these TOOLS may install pkg.
func (t *Tools) installs(pkg string) bool {
	if t == nil {
		return false
	}
	for _, p := range t.Packages {
		if p == pkg {
			return true
		}
		if pre, ok := strings.CutSuffix(p, "*"); ok && strings.HasPrefix(pkg, pre) {
			return true
		}
	}
	return false
}

// provides is the value of provides(...), which only tools() takes.
type provides struct{ packages, tools []string }

func (p *provides) String() string        { return "provides(...)" }
func (p *provides) Type() string          { return "provides" }
func (p *provides) Freeze()               {}
func (p *provides) Truth() starlark.Bool  { return true }
func (p *provides) Hash() (uint32, error) { return 0, errors.New("provides cannot be hashed") }

// stringList is the argument name as a list of strings; none if it was not
// given.
func stringList(b *starlark.Builtin, name string, v starlark.Value) ([]string, error) {
	if v == nil {
		return nil, nil
	}
	l, ok := v.(*starlark.List)
	if !ok {
		return nil, fmt.Errorf("%s: %s: want a list of strings, got %s", b.Name(), name, v.Type())
	}
	out := make([]string, 0, l.Len())
	for i := range l.Len() {
		s, ok := l.Index(i).(starlark.String)
		if !ok {
			return nil, fmt.Errorf("%s: %s[%d]: want a string, got %s", b.Name(), name, i, l.Index(i).Type())
		}
		out = append(out, string(s))
	}
	return out, nil
}

// builtinProvides is provides(packages, tools): the packages that the module
// may install and the commands that come with them.
func builtinProvides(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var pk, tl starlark.Value
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "packages?", &pk, "tools?", &tl); err != nil {
		return nil, err
	}
	p := &provides{}
	var err error
	if p.packages, err = stringList(b, "packages", pk); err != nil {
		return nil, err
	}
	if p.tools, err = stringList(b, "tools", tl); err != nil {
		return nil, err
	}
	for _, n := range p.packages {
		if !packageName.MatchString(n) {
			return nil, fmt.Errorf("%s: package %q: a package name, with * only at its end (or * alone: any package)", b.Name(), n)
		}
	}
	if d := duplicate(p.packages); d != "" {
		return nil, fmt.Errorf("%s: package %s is given twice", b.Name(), d)
	}
	return p, nil
}

// builtinTools is tools(required, optional, provides): the commands that the
// scripts of the module run on a host, beyond the base set. A command is
// declared once, and never one of the base set, nor sudo or doas, which are
// for the engine to run.
func builtinTools(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var req, opt starlark.Value
	var pv starlark.Value = starlark.None
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "required?", &req, "optional?", &opt, "provides?", &pv); err != nil {
		return nil, err
	}
	t := &Tools{}
	var err error
	if t.Required, err = stringList(b, "required", req); err != nil {
		return nil, err
	}
	if t.Optional, err = stringList(b, "optional", opt); err != nil {
		return nil, err
	}
	switch p := pv.(type) {
	case starlark.NoneType:
	case *provides:
		t.Provides, t.Packages = p.tools, p.packages
	default:
		return nil, fmt.Errorf("%s: provides: want provides(...), got %s", b.Name(), pv.Type())
	}
	all := slices.Concat(t.Required, t.Optional, t.Provides)
	for _, n := range all {
		switch {
		case !toolName.MatchString(n):
			return nil, fmt.Errorf("%s: %q is not the name of a command", b.Name(), n)
		case n == "sudo" || n == "doas":
			return nil, fmt.Errorf("%s: %s is the engine's: use _become", b.Name(), n)
		case shellBase(n, true):
			return nil, fmt.Errorf("%s: %s is in the base set every module has: leave it out", b.Name(), n)
		}
	}
	if d := duplicate(all); d != "" {
		return nil, fmt.Errorf("%s: %s is declared twice", b.Name(), d)
	}
	if len(t.Required) > maxProbe {
		return nil, fmt.Errorf("%s: more than %d required tools", b.Name(), maxProbe)
	}
	return t, nil
}

// duplicate is the first name that is in the list twice, or "".
func duplicate(names []string) string {
	seen := map[string]bool{}
	for _, n := range names {
		if seen[n] {
			return n
		}
		seen[n] = true
	}
	return ""
}

// literalTools tells whether the TOOLS of a module are made of literals
// only, so that preflight reads them as written (spec §2): tools(...) whose
// arguments are literals or provides(...) of literals.
func literalTools(e syntax.Expr) bool { return literalCall(e, "tools") }

// literalCall says whether e is a call of fn whose arguments all have names
// and literal values, so that it can be read without running the module. The
// one exception is provides(...) inside tools(...).
func literalCall(e syntax.Expr, fn string) bool {
	call, ok := e.(*syntax.CallExpr)
	if !ok {
		return false
	}
	if id, ok := call.Fn.(*syntax.Ident); !ok || id.Name != fn {
		return false
	}
	for _, a := range call.Args {
		kw, ok := a.(*syntax.BinaryExpr)
		if !ok || kw.Op != syntax.EQ {
			return false
		}
		if _, ok := kw.Y.(*syntax.CallExpr); ok {
			if fn != "tools" || !literalCall(kw.Y, "provides") {
				return false
			}
			continue
		}
		if _, ok := literalValue(kw.Y); !ok {
			return false
		}
	}
	return true
}

// checkedModule tells whether the module of a position's file answers for
// its TOOLS: the engine's @std modules and test files do not.
func checkedModule(filename string) bool {
	return !strings.HasPrefix(filename, "@std//") && !strings.HasSuffix(filename, "_test.star")
}

// toolsList joins names for a message: "curl", "curl and jq", "a, b and c".
func toolsList(names []string) string {
	names = slices.Sorted(slices.Values(names))
	switch len(names) {
	case 0:
		return ""
	case 1:
		return names[0]
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// scriptName is how a finding names a script: its file, or "script".
func scriptName(src string) string {
	if src == "" {
		return "script"
	}
	return "script " + path.Clean(src)
}

// scriptInputs are the inputs of the cmd operations that hold shell code.
var scriptInputs = map[string][]string{
	"cmd.sh":     {"script", "src"},
	"cmd.query":  {"script", "src"},
	"cmd.ensure": {"check", "script", "src"},
	"cmd.raw":    {"line"},
}

// toolsChecked tells whether the TOOLS check reads the calls of op.
func toolsChecked(op string) bool {
	_, ok := scriptInputs[op]
	return ok || op == "cmd.run" || op == "pkg.package" || op == "facts.tools"
}

// toolsFindings checks one call of op against the TOOLS of the module that
// makes it. vals are the inputs whose values are known, and argv0 the
// command of cmd.run when it is; opaque names the inputs given whose values
// are not (preflight: not literals); read returns a file of the project.
func toolsFindings(t *Tools, op string, vals map[string]starlark.Value, opaque map[string]bool, read func(string) ([]byte, error)) []string {
	var out []string
	add := func(format string, args ...any) { out = append(out, fmt.Sprintf(format, args...)) }
	bash := false
	if s, ok := vals["interpreter"].(starlark.String); ok && s == "bash" {
		bash = true
	}
	for _, k := range scriptInputs[op] {
		if opaque[k] {
			add("%s: %s is not a literal, so sidera cannot read the commands it runs", op, k)
			continue
		}
		s, ok := vals[k].(starlark.String)
		if !ok {
			continue
		}
		name, text := "script", string(s)
		if k == "src" {
			b, err := read(text)
			if err != nil {
				continue // the file check reports it
			}
			name, text = scriptName(text), string(b)
		}
		out = append(out, t.script(name, text, bash && op != "cmd.raw")...)
	}
	switch op {
	case "cmd.run":
		if opaque["argv0"] {
			add("cmd.run: the command (argv[0]) is not a literal, so sidera cannot tell what it runs")
		} else if s, ok := vals["argv0"].(starlark.String); ok {
			name := path.Base(string(s))
			switch {
			case name == "sudo" || name == "doas":
				add("cmd.run runs %s, which is the engine's: use _become", name)
			case slices.Contains(runsCode, name) || slices.Contains(runsOthers, name):
				add("cmd.run runs %s, which runs other commands that sidera cannot read", name)
			case !t.runs(name, false):
				add("cmd.run runs %s, which the module does not declare in TOOLS", name)
			}
		}
	case "pkg.package":
		if st, ok := vals["state"].(starlark.String); ok && st == "absent" {
			break
		}
		for _, n := range append(items(vals["names"]), vals["name"]) {
			if s, ok := n.(starlark.String); ok && !t.installs(string(s)) {
				add("pkg.package installs %s, which the module does not declare in TOOLS (provides(packages = ...))", string(s))
			}
		}
	case "facts.tools":
		var bad []string
		for _, n := range items(vals["names"]) {
			if s, ok := n.(starlark.String); ok && !t.probes(string(s)) {
				bad = append(bad, string(s))
			}
		}
		if len(bad) > 0 {
			add("facts.tools looks for %s, which the module does not declare in TOOLS as required or optional", toolsList(bad))
		}
	}
	return out
}

// items are those of a value that a list argument takes: a tuple is one too.
func items(v starlark.Value) []starlark.Value {
	l, ok := v.(starlark.Indexable)
	if _, text := v.(starlark.String); !ok || text {
		return nil
	}
	out := make([]starlark.Value, l.Len())
	for i := range out {
		out[i] = l.Index(i)
	}
	return out
}

// script checks the commands of one script against t.
func (t *Tools) script(name, text string, bash bool) []string {
	uses, finds := shellCommands(text, bash)
	var out []string
	for _, f := range finds {
		out = append(out, fmt.Sprintf("%s: %s", name, f))
	}
	seen := map[string]bool{}
	for _, u := range uses {
		if seen[u.name] || t.runs(u.name, bash || u.bash) {
			continue
		}
		seen[u.name] = true
		out = append(out, fmt.Sprintf("%s: line %d: runs %s, which the module does not declare in TOOLS", name, u.line, u.name))
	}
	return out
}

// declared checks a call against the TOOLS of the module that makes it, with
// the values it has (§4.2), and returns that module's file, empty when the
// module does not answer for its TOOLS.
func (r *runtime) declared(thr *starlark.Thread, o *Operation, given map[string]starlark.Value) (string, error) {
	if r.moduleTools == nil {
		return "", nil
	}
	pos, ok := callerPos(thr)
	if !ok {
		return "", nil
	}
	mod := pos.Filename()
	if !checkedModule(mod) {
		return "", nil
	}
	if !toolsChecked(o.Name()) {
		return mod, nil
	}
	vals := map[string]starlark.Value{}
	for k, v := range given {
		vals[k] = v
	}
	if l := items(given["argv"]); len(l) > 0 {
		vals["argv0"] = l[0]
	}
	msgs := toolsFindings(r.moduleTools(mod), o.Name(), vals, nil, r.script)
	if len(msgs) > 0 {
		return "", &OpError{Kind: KindUndeclared, Message: strings.Join(msgs, "; ")}
	}
	return mod, nil
}

// script reads a script of the project once per run.
func (r *runtime) script(rel string) ([]byte, error) {
	r.mu.Lock()
	b, ok := r.scripts[rel]
	r.mu.Unlock()
	if ok {
		return b, nil
	}
	if r.readFile == nil {
		return nil, os.ErrNotExist
	}
	b, err := r.readFile(rel)
	if err != nil {
		return nil, err
	}
	if len(b) > maxScript {
		return nil, fmt.Errorf("%s: more than 1 MiB", rel)
	}
	r.mu.Lock()
	if r.scripts == nil {
		r.scripts = map[string][]byte{}
	}
	r.scripts[rel] = b
	r.mu.Unlock()
	return b, nil
}

// needs checks that the host of scope has the required tools of module mod,
// before its first operation there (§4.3): found once, they are not looked
// for again in the run; missing, they are, since a step may install them.
func (r *runtime) needs(ctx context.Context, mod string, scope Scope) error {
	if mod == "" || scope.Host == nil || r.features == nil || r.moduleTools == nil {
		return nil
	}
	t := r.moduleTools(mod)
	if t == nil || len(t.Required) == 0 {
		return nil
	}
	key := mod + "\x00" + scope.Host.Name
	r.mu.Lock()
	done := r.probed[key]
	r.mu.Unlock()
	if done {
		return nil
	}
	found, err := r.features(ctx, scope.Host, t.Required)
	if err != nil {
		return fmt.Errorf("looking for the tools of %s: %w", mod, err)
	}
	var missing []string
	for _, n := range t.Required {
		if _, ok := found[n]; !ok {
			missing = append(missing, n)
		}
	}
	if len(missing) == 0 {
		r.mu.Lock()
		if r.probed == nil {
			r.probed = map[string]bool{}
		}
		r.probed[key] = true
		r.mu.Unlock()
		return nil
	}
	verb := "is"
	if len(missing) > 1 {
		verb = "are"
	}
	msg := fmt.Sprintf("%s: host %s: needs %s, which %s not installed", mod, scope.Host.Name, toolsList(missing), verb)
	if r.checking() {
		r.emit(scope.TaskID, event.Warn, map[string]any{"msg": msg, "op": scope.Op, "host": scope.Host.Name, "kind": "missing_tool"})
		return nil
	}
	return &OpError{Kind: "missing_tool", Message: msg}
}

// callerPos is the innermost position in a module's source of the call
// running on thr: builtins such as attempt and retry in between do not count.
func callerPos(thr *starlark.Thread) (syntax.Position, bool) {
	for i := 1; i < thr.CallStackDepth(); i++ {
		if p := thr.CallFrame(i).Pos; p.Filename() != "<builtin>" {
			return p, true
		}
	}
	return syntax.Position{}, false
}

// ReadTools reads the TOOLS of a module from its source, without running it:
// they are literals (§2). A module without TOOLS gives nil.
func ReadTools(filename string, src []byte) (*Tools, error) {
	v, pos, err := readGlobal(filename, src, "TOOLS", "tools", literalTools)
	if v == nil || err != nil {
		return nil, err
	}
	t, ok := v.(*Tools)
	if !ok {
		return nil, fmt.Errorf("%s: TOOLS must be made by tools(...), not %s", pos, v.Type())
	}
	return t, nil
}

// readGlobal evaluates the declaration a module assigns to the global name,
// a call of the builtin fn with literals only, without running the module;
// nil when the module has none.
func readGlobal(filename string, src []byte, name, fn string, literal func(syntax.Expr) bool) (starlark.Value, syntax.Position, error) {
	f, err := fileOptions.Parse(filename, src, 0)
	if err != nil {
		return nil, syntax.Position{}, err
	}
	for _, st := range f.Stmts {
		rhs := assigns(st, name)
		if rhs == nil {
			continue
		}
		pos, _ := st.Span()
		if !literal(rhs) {
			return nil, pos, fmt.Errorf("%s: %s must be %s(...) of literals only, so that it reads as written", pos, name, fn)
		}
		thr := &starlark.Thread{Name: fn + " " + filename}
		thr.SetMaxExecutionSteps(10000)
		v, err := starlark.EvalExprOptions(fileOptions, thr, rhs, starlark.StringDict{
			"tools":    starlark.NewBuiltin("tools", builtinTools),
			"provides": starlark.NewBuiltin("provides", builtinProvides),
			"requires": starlark.NewBuiltin("requires", builtinRequires),
		})
		if err != nil {
			return nil, pos, fmt.Errorf("%s: %w", pos, err)
		}
		return v, pos, nil
	}
	return nil, syntax.Position{}, nil
}

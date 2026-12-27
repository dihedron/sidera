package lang

import (
	"bytes"
	"cmp"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"go.starlark.net/resolve"
	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
	"go.starlark.net/syntax"

	"github.com/dihedron/sidera/internal/secret"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

// The static checks of course preflight (.specs/sidera-preflight.md): the
// operation calls of a module, against the manifests, and its futures.

// finding is one thing preflight reports.
type finding struct {
	pos syntax.Position
	msg string
}

// checker holds what the checks of a module need from outside it.
type checker struct {
	reg     *Registry                       // nil: no operation is checked
	spaces  func(label, name string) string // the operation namespace that a name of another module is, or ""
	dir     string                          // the project, or the module from Git, for src
	git     bool                            // the module comes from Git
	tools   *Tools                          // the module's TOOLS
	checked bool                            // the module answers for its TOOLS
	warn    func(string)                    // what does not stop a run
}

// checkModule reports what is wrong with a module, in the order of its lines.
func (c checker) checkModule(rel string, src []byte) []error {
	f, err := fileOptions.Parse(rel, src, 0)
	if err != nil {
		return []error{err}
	}
	if err := resolve.File(f, Predeclared(rel).Has, starlark.Universe.Has); err != nil {
		return []error{err}
	}
	var errs []error
	for _, x := range c.findings(f, rel, src) {
		errs = append(errs, fmt.Errorf("%s: %s", x.pos, x.msg))
	}
	return errs
}

// findings runs the static checks on a module that was parsed and resolved,
// and gives what they find in the order of its lines.
func (c checker) findings(f *syntax.File, rel string, src []byte) []finding {
	var fs []finding
	if c.reg != nil {
		fs = c.calls(f)
	}
	for _, st := range f.Stmts {
		if as, ok := st.(*syntax.AssignStmt); ok {
			if id, ok := as.LHS.(*syntax.Ident); ok && id.Name == "TOOLS" && !literalTools(as.RHS) {
				fs = append(fs, finding{id.NamePos, "TOOLS must be tools(...) of literals only, so that it reads as written"})
			}
		}
	}
	fs = append(fs, c.unused(f, rel, src)...)
	fs = append(fs, patterns(f)...)
	fs = append(fs, c.secrets(f)...)
	fs = append(fs, c.templates(f)...)
	a := &futures{tracked: map[*syntax.Ident]*future{}, outer: map[*syntax.Ident]*future{}}
	a.body(f.Stmts)
	a.end()
	fs = append(fs, a.found...)
	slices.SortStableFunc(fs, func(x, y finding) int {
		return cmp.Or(cmp.Compare(x.pos.Line, y.pos.Line), cmp.Compare(x.pos.Col, y.pos.Col))
	})
	return fs
}

func binding(id *syntax.Ident) *resolve.Binding {
	b, _ := id.Binding.(*resolve.Binding)
	return b
}

// key names a variable: its first binding, the same in the functions that
// use it as a free variable.
func key(id *syntax.Ident) *syntax.Ident {
	if b := binding(id); b != nil {
		return b.First
	}
	return nil
}

// namespaces finds the names a module binds to operation namespaces: by
// load("@op//ns", ...), or by a load of a module that re-exports one.
func (c checker) namespaces(f *syntax.File) map[*syntax.Ident]string {
	ns := map[*syntax.Ident]string{}
	for _, s := range f.Stmts {
		ls, ok := s.(*syntax.LoadStmt)
		if !ok {
			continue
		}
		label := ls.ModuleName()
		for i, to := range ls.To {
			b, from := key(to), ls.From[i].Name
			if b == nil {
				continue
			}
			if n, ok := strings.CutPrefix(label, "@op//"); ok {
				if from == n && c.reg.namespaces[n] != nil {
					ns[b] = n
				}
				continue
			}
			if c.spaces == nil {
				continue
			}
			if n := c.spaces(label, from); n != "" {
				ns[b] = n
			}
		}
	}
	return ns
}

// reExport tells whether m is what load("@op//ns", "ns") gives.
func (r *Registry) reExport(m *starlarkstruct.Module) bool {
	if r == nil {
		return false
	}
	ops := r.namespaces[m.Name]
	if ops == nil || len(m.Members) == 0 {
		return false
	}
	for n, v := range m.Members {
		b, ok := v.(*starlark.Builtin)
		if !ok || ops[n] == nil || b.Name() != m.Name+"."+n {
			return false
		}
	}
	return true
}

// calls checks the operation calls of a module.
func (c checker) calls(f *syntax.File) []finding {
	ns := c.namespaces(f)
	if len(ns) == 0 {
		return nil
	}
	var fs []finding
	syntax.Walk(f, func(n syntax.Node) bool {
		call, ok := n.(*syntax.CallExpr)
		if !ok {
			return true
		}
		dot, ok := call.Fn.(*syntax.DotExpr)
		if !ok {
			return true
		}
		id, ok := dot.X.(*syntax.Ident)
		if !ok {
			return true
		}
		if space, ok := ns[key(id)]; ok {
			fs = append(fs, c.call(space, dot.Name, call)...)
		}
		return true
	})
	return fs
}

var optionNames = []string{"_become", "_check", "_name", "_timeout"}

// call checks one call of an operation of namespace space.
func (c checker) call(space string, name *syntax.Ident, call *syntax.CallExpr) []finding {
	var fs []finding
	add := func(pos syntax.Position, format string, args ...any) {
		fs = append(fs, finding{pos, fmt.Sprintf(format, args...)})
	}
	o := c.reg.namespaces[space][name.Name]
	if o == nil {
		names := make([]string, 0, len(c.reg.namespaces[space]))
		for n := range c.reg.namespaces[space] {
			names = append(names, n)
		}
		add(name.NamePos, "%s has no operation %s%s", space, name.Name, suggest(name.Name, names))
		return fs
	}
	type kwarg struct {
		name  *syntax.Ident
		value syntax.Expr
	}
	var (
		kwargs         []kwarg
		positional     int
		star, starstar bool
	)
	for _, a := range call.Args {
		switch a := a.(type) {
		case *syntax.BinaryExpr:
			if id, ok := a.X.(*syntax.Ident); ok && a.Op == syntax.EQ {
				kwargs = append(kwargs, kwarg{id, a.Y})
				continue
			}
		case *syntax.UnaryExpr:
			if a.Op == syntax.STAR {
				star = true
				continue
			}
			if a.Op == syntax.STARSTAR {
				starstar = true
				continue
			}
		}
		positional++
	}
	if !star {
		want := ""
		switch o.Desc.GetKind() {
		case pluginv1.OperationKind_OPERATION_KIND_TARGET:
			want = "a host"
		case pluginv1.OperationKind_OPERATION_KIND_API:
			want = "an endpoint"
		}
		switch {
		case want == "" && positional > 0:
			add(name.NamePos, "%s: arguments are given by name", o.Name())
		case want != "" && positional != 1:
			add(name.NamePos, "%s: want %s and then arguments by name, got %d positional arguments", o.Name(), want, positional)
		}
	}
	var fields []string
	types := map[string]*Type{}
	if o.in != nil {
		fields, types = o.in.fields, o.in.types
	}
	given := map[string]bool{}
	var options []starlark.Tuple
	for _, kw := range kwargs {
		k := kw.name.Name
		given[k] = true
		v, literal := literalValue(kw.value)
		if strings.HasPrefix(k, "_") {
			if !slices.Contains(optionNames, k) {
				add(kw.name.NamePos, "%s: unknown option %s (%s)", o.Name(), k, strings.Join(optionNames, ", "))
			} else if literal {
				options = append(options, starlark.Tuple{starlark.String(k), v})
			}
			continue
		}
		t, ok := types[k]
		if !ok {
			add(kw.name.NamePos, "%s: no argument %s%s", o.Name(), k, suggest(k, fields))
			continue
		}
		if !literal {
			continue
		}
		at, _ := kw.value.Span()
		if _, err := t.Check(v, o.Name()+"."+k); err != nil {
			add(at, "%s", err)
		}
		if s, ok := v.(starlark.String); ok && slices.Contains(o.files, k) {
			c.file(add, at, k, string(s))
			if strings.HasPrefix(o.Name(), "cmd.") && !filepath.IsAbs(string(s)) {
				if b, err := readScript(c.dir, string(s)); err == nil && bytes.Contains(b, []byte("\r\n")) {
					c.warn(fmt.Sprintf("%s: %s has CRLF line endings, which sidera sends as LF; \"*.sh text eol=lf\" in .gitattributes prevents them", at, s))
				}
			}
		}
	}
	if c.checked && toolsChecked(o.Name()) {
		for _, msg := range c.toolsOfCall(o.Name(), call) {
			add(name.NamePos, "%s", msg)
		}
	}
	if len(options) > 0 {
		if _, _, err := o.split(options); err != nil {
			add(name.NamePos, "%s", err)
		}
	}
	if !star && !starstar && o.in != nil {
		for _, f := range fields {
			if _, d := o.in.defaults[f]; !given[f] && !d && types[f].kind != "optional" {
				add(name.NamePos, "%s: missing argument %s", o.Name(), f)
			}
		}
	}
	return fs
}

// literalValue is the value of an expression made of literals only.
func literalValue(e syntax.Expr) (starlark.Value, bool) {
	switch e := e.(type) {
	case *syntax.Literal:
		switch v := e.Value.(type) {
		case string:
			if e.Token == syntax.BYTES {
				return starlark.Bytes(v), true
			}
			return starlark.String(v), true
		case int64:
			return starlark.MakeInt64(v), true
		case *big.Int:
			return starlark.MakeBigInt(v), true
		case float64:
			return starlark.Float(v), true
		}
	case *syntax.Ident:
		if b := binding(e); b != nil && b.Scope == resolve.Universal {
			switch e.Name {
			case "True", "False", "None":
				return starlark.Universe[e.Name], true
			}
		}
	case *syntax.ParenExpr:
		return literalValue(e.X)
	case *syntax.UnaryExpr:
		if e.Op == syntax.MINUS || e.Op == syntax.PLUS {
			if v, ok := literalValue(e.X); ok {
				if r, err := starlark.Unary(e.Op, v); err == nil {
					return r, true
				}
			}
		}
	case *syntax.ListExpr:
		vs, ok := literalValues(e.List)
		if ok {
			return starlark.NewList(vs), true
		}
	case *syntax.TupleExpr:
		vs, ok := literalValues(e.List)
		if ok {
			return starlark.Tuple(vs), true
		}
	case *syntax.DictExpr:
		d := starlark.NewDict(len(e.List))
		for _, x := range e.List {
			entry, ok := x.(*syntax.DictEntry)
			if !ok {
				return nil, false
			}
			k, ok := literalValue(entry.Key)
			if !ok {
				return nil, false
			}
			v, ok := literalValue(entry.Value)
			if !ok {
				return nil, false
			}
			if err := d.SetKey(k, v); err != nil {
				return nil, false
			}
		}
		return d, true
	}
	return nil, false
}

// literalValues are the values of the expressions; false if one of them is
// not a literal.
func literalValues(es []syntax.Expr) ([]starlark.Value, bool) {
	vs := make([]starlark.Value, len(es))
	for i, x := range es {
		v, ok := literalValue(x)
		if !ok {
			return nil, false
		}
		vs[i] = v
	}
	return vs, true
}

// suggest is " (did you mean x?)" when x is the one nearest name, at most two
// edits away; "" otherwise.
func suggest(name string, names []string) string {
	best, n := "", 0
	dist := 3
	for _, c := range names {
		switch d := editDistance(name, c); {
		case d < dist:
			best, dist, n = c, d, 1
		case d == dist:
			n++
		}
	}
	if n != 1 {
		return ""
	}
	return " (did you mean " + best + "?)"
}

// editDistance is the Levenshtein distance of a and b, in bytes.
func editDistance(a, b string) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i := 1; i <= len(a); i++ {
		prev := row[0]
		row[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			prev, row[j] = row[j], min(row[j]+1, row[j-1]+1, prev+cost)
		}
	}
	return row[len(b)]
}

// --- Futures (spec §7; .specs/sidera-preflight.md §4) ---

// future is a name bound to futures.
type future struct {
	name   string
	pos    syntax.Position
	joined bool // or handed to another future name, or already reported
}

// futures checks one function body: a future is joined in the function
// that made it, and goes nowhere else.
type futures struct {
	tracked map[*syntax.Ident]*future // this function's future names
	outer   map[*syntax.Ident]*future // those of the enclosing functions
	found   []finding
}

// patterns compiles the literal patterns of the calls of the predeclared re,
// so that a bad one is found before a run (.specs/sidera-course-text.md §2.3).
func patterns(f *syntax.File) []finding {
	var fs []finding
	syntax.Walk(f, func(n syntax.Node) bool {
		call, ok := n.(*syntax.CallExpr)
		if !ok {
			return true
		}
		dot, ok := call.Fn.(*syntax.DotExpr)
		if !ok || !isBuiltin(dot.X, "re") || dot.Name.Name == "escape" {
			return true
		}
		var arg syntax.Expr
		for i, a := range call.Args {
			if kw, ok := a.(*syntax.BinaryExpr); ok && kw.Op == syntax.EQ {
				if id, ok := kw.X.(*syntax.Ident); ok && id.Name == "pattern" {
					arg = kw.Y
				}
			} else if i == 0 {
				arg = a
			}
		}
		lit, ok := arg.(*syntax.Literal)
		if !ok || lit.Token != syntax.STRING {
			return true
		}
		if _, err := compilePattern(nil, lit.Value.(string)); err != nil {
			fs = append(fs, finding{dot.Name.NamePos, "re." + dot.Name.Name + ": " + err.Error()})
		}
		return true
	})
	return fs
}

// secrets checks the literal references of secret(): they parse, and their
// backend is built in or served by a plugin (.specs/sidera-secret-sources.md
// §3.1). A finding names the backend, never the location.
func (c checker) secrets(f *syntax.File) []finding {
	if c.reg == nil {
		return nil
	}
	served := c.reg.SecretBackends()
	var fs []finding
	syntax.Walk(f, func(n syntax.Node) bool {
		call, ok := n.(*syntax.CallExpr)
		if !ok || !isBuiltin(call.Fn, "secret") || len(call.Args) != 1 {
			return true
		}
		lit, ok := call.Args[0].(*syntax.Literal)
		if !ok || lit.Token != syntax.STRING {
			return true
		}
		r, err := secret.Parse(lit.Value.(string))
		switch {
		case err != nil:
			fs = append(fs, finding{lit.TokenPos, "secret: invalid reference: " + err.Error()})
		case !secret.Builtin(r.Backend) && served[r.Backend] == "":
			fs = append(fs, finding{lit.TokenPos, fmt.Sprintf("secret: no plugin in sidera.lock resolves %q", r.Backend)})
		}
		return true
	})
	return fs
}

// isBuiltin says whether e is the builtin name, and not a variable of the
// module that hides it.
func isBuiltin(e syntax.Expr, name string) bool {
	id, ok := e.(*syntax.Ident)
	if !ok || id.Name != name {
		return false
	}
	b := binding(id)
	return b != nil && b.Scope == resolve.Predeclared
}

func isSpawn(e syntax.Expr) bool {
	call, ok := e.(*syntax.CallExpr)
	return ok && isBuiltin(call.Fn, "spawn")
}

// nested starts the check of a function inside this one.
func (a *futures) nested() *futures {
	outer := map[*syntax.Ident]*future{}
	for b, f := range a.outer {
		outer[b] = f
	}
	for b, f := range a.tracked {
		outer[b] = f
	}
	return &futures{tracked: map[*syntax.Ident]*future{}, outer: outer}
}

// end reports the future names of the body that were never joined.
func (a *futures) end() {
	for _, f := range a.tracked {
		if !f.joined {
			a.found = append(a.found, finding{f.pos, fmt.Sprintf("the future %s is never joined", f.name)})
		}
	}
}

func (a *futures) child(c *futures) { a.found = append(a.found, c.found...) }

// isFuture tells whether e gives futures: a spawn, a future name, or a list
// of them, made by hand, by a comprehension or by +.
func (a *futures) isFuture(e syntax.Expr) bool {
	switch e := e.(type) {
	case *syntax.CallExpr:
		return isSpawn(e)
	case *syntax.Ident:
		return a.tracked[key(e)] != nil
	case *syntax.ParenExpr:
		return a.isFuture(e.X)
	case *syntax.ListExpr:
		if len(e.List) == 0 {
			return false
		}
		for _, x := range e.List {
			if !a.isFuture(x) {
				return false
			}
		}
		return true
	case *syntax.Comprehension:
		if e.Curly {
			return false
		}
		if a.isFuture(e.Body) {
			return true
		}
		for _, cl := range e.Clauses {
			if fc, ok := cl.(*syntax.ForClause); ok && a.isFuture(fc.X) {
				if id, ok := e.Body.(*syntax.Ident); ok && identIn(id, fc.Vars) {
					return true
				}
			}
		}
	case *syntax.BinaryExpr:
		return e.Op == syntax.PLUS && a.isFuture(e.X) && a.isFuture(e.Y)
	}
	return false
}

// identIn tells whether id is one of the names a for clause binds.
func identIn(id *syntax.Ident, vars syntax.Expr) bool {
	v, ok := vars.(*syntax.Ident)
	return ok && key(v) == key(id)
}

// body looks at the statements in order.
func (a *futures) body(stmts []syntax.Stmt) {
	for _, s := range stmts {
		a.stmt(s)
	}
}

// stmt looks at every expression of a statement, and tells expr what happens
// to its value: the words end up in the message to the author. A nested
// function is looked at on its own, and then joined to the one around it.
func (a *futures) stmt(s syntax.Stmt) {
	switch s := s.(type) {
	case *syntax.AssignStmt:
		if a.assign(s.LHS, s.RHS, s.Op) {
			return
		}
		reason := "used"
		switch s.LHS.(type) {
		case *syntax.DotExpr, *syntax.IndexExpr:
			reason = "stored"
		}
		a.expr(s.RHS, reason)
		if _, ok := s.LHS.(*syntax.Ident); !ok {
			a.expr(s.LHS, "used")
		}
	case *syntax.ExprStmt:
		a.expr(s.X, "discarded")
	case *syntax.ReturnStmt:
		if s.Result != nil {
			a.expr(s.Result, "returned")
		}
	case *syntax.IfStmt:
		a.expr(s.Cond, "used")
		a.body(s.True)
		a.body(s.False)
	case *syntax.ForStmt:
		a.expr(s.X, "used in a for loop")
		a.body(s.Body)
	case *syntax.WhileStmt:
		a.expr(s.Cond, "used")
		a.body(s.Body)
	case *syntax.DefStmt:
		for _, p := range s.Params {
			a.expr(p, "used as a default")
		}
		c := a.nested()
		c.body(s.Body)
		c.end()
		a.child(c)
	}
}

// assign binds futures to names, element by element; false when the
// assignment is not one of futures to plain names.
func (a *futures) assign(lhs, rhs syntax.Expr, op syntax.Token) bool {
	if l, ok := lhs.(*syntax.TupleExpr); ok && op == syntax.EQ {
		var r []syntax.Expr
		switch x := rhs.(type) {
		case *syntax.TupleExpr:
			r = x.List
		case *syntax.ListExpr:
			r = x.List
		}
		if len(r) != len(l.List) {
			return false
		}
		for i := range r {
			if _, ok := l.List[i].(*syntax.Ident); !ok || !a.isFuture(r[i]) {
				return false
			}
		}
		for i := range r {
			a.assign(l.List[i], r[i], op)
		}
		return true
	}
	id, ok := lhs.(*syntax.Ident)
	if !ok || !a.isFuture(rhs) {
		return false
	}
	b := key(id)
	if op != syntax.EQ && (op != syntax.PLUS_EQ || a.tracked[b] == nil) {
		return false
	}
	a.consume(rhs)
	if b != nil && a.tracked[b] == nil {
		a.tracked[b] = &future{name: id.Name, pos: id.NamePos}
	}
	if b != nil && op == syntax.EQ {
		a.tracked[b].joined = false
	}
	return true
}

// consume walks futures handed to a future name: the names hand theirs on,
// and the arguments of the spawns are checked.
func (a *futures) consume(e syntax.Expr) {
	switch e := e.(type) {
	case *syntax.CallExpr:
		a.args(e)
	case *syntax.Ident:
		if f := a.tracked[key(e)]; f != nil {
			f.joined = true
		}
	case *syntax.ParenExpr:
		a.consume(e.X)
	case *syntax.ListExpr:
		for _, x := range e.List {
			a.consume(x)
		}
	case *syntax.BinaryExpr:
		a.consume(e.X)
		a.consume(e.Y)
	case *syntax.Comprehension:
		for _, cl := range e.Clauses {
			switch cl := cl.(type) {
			case *syntax.ForClause:
				if a.isFuture(cl.X) {
					a.consume(cl.X)
				} else {
					a.expr(cl.X, "used")
				}
			case *syntax.IfClause:
				a.expr(cl.Cond, "used")
			}
		}
		if _, ok := e.Body.(*syntax.Ident); !ok {
			a.consume(e.Body)
		}
	}
}

// args checks the arguments of a call: a future passed to a function escapes.
func (a *futures) args(call *syntax.CallExpr) {
	to := "a call"
	if id, ok := call.Fn.(*syntax.Ident); ok {
		to = id.Name + "()"
	} else if d, ok := call.Fn.(*syntax.DotExpr); ok {
		to = d.Name.Name + "()"
	}
	for _, x := range call.Args {
		a.expr(x, "passed to "+to)
	}
}

// expr reports the futures in e, which goes where reason says.
func (a *futures) expr(e syntax.Expr, reason string) {
	syntax.Walk(e, func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.Ident:
			b := key(n)
			if f := a.tracked[b]; f != nil && !f.joined {
				f.joined = true // reported once
				a.found = append(a.found, finding{n.NamePos, fmt.Sprintf("the future %s (%s) escapes without join: %s", f.name, f.pos, reason)})
			} else if f := a.outer[b]; f != nil {
				a.found = append(a.found, finding{n.NamePos, fmt.Sprintf("the future %s (%s) escapes without join: captured by a nested function", f.name, f.pos)})
			}
		case *syntax.CallExpr:
			switch {
			case isBuiltin(n.Fn, "join"):
				a.join(n)
			case isSpawn(n):
				pos, _ := n.Span()
				a.found = append(a.found, finding{pos, "a future of spawn escapes without join: " + reason})
				a.args(n)
			default:
				a.expr(n.Fn, "used")
				a.args(n)
			}
			return false
		case *syntax.LambdaExpr:
			c := a.nested()
			c.expr(n.Body, "returned")
			a.child(c)
			return false
		}
		return true
	})
}

// join marks the futures in its arguments joined.
func (a *futures) join(call *syntax.CallExpr) {
	syntax.Walk(call, func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.Ident:
			if f := a.tracked[key(n)]; f != nil {
				f.joined = true
			} else if f := a.outer[key(n)]; f != nil {
				a.found = append(a.found, finding{n.NamePos, fmt.Sprintf("the future %s (%s) escapes without join: captured by a nested function", f.name, f.pos)})
			}
		case *syntax.CallExpr:
			if n != call && !isSpawn(n) && !isBuiltin(n.Fn, "range") {
				a.args(n)
				return false
			}
		case *syntax.LambdaExpr:
			return false
		}
		return true
	})
}

// templates checks the files that template.render(src = "...") names.
func (c checker) templates(f *syntax.File) []finding {
	var fs []finding
	add := func(pos syntax.Position, format string, args ...any) {
		fs = append(fs, finding{pos, fmt.Sprintf(format, args...)})
	}
	syntax.Walk(f, func(n syntax.Node) bool {
		call, ok := n.(*syntax.CallExpr)
		if !ok {
			return true
		}
		dot, ok := call.Fn.(*syntax.DotExpr)
		if !ok || dot.Name.Name != "render" || !isBuiltin(dot.X, "template") {
			return true
		}
		for i, a := range call.Args {
			kw, ok := a.(*syntax.BinaryExpr)
			if !ok || kw.Op != syntax.EQ {
				if u, ok := a.(*syntax.UnaryExpr); i == 0 && (!ok || u.Op != syntax.STARSTAR) {
					return true // the text is given: src is a name in the data
				}
				continue
			}
			if id, ok := kw.X.(*syntax.Ident); ok && id.Name == "src" {
				if s, ok := literalValue(kw.Y); ok && s.Type() == "string" {
					at, _ := kw.Y.Span()
					c.file(add, at, "src", string(s.(starlark.String)))
				}
			}
		}
		return true
	})
	return fs
}

// file checks an input that names a file of the project, or of the module
// from Git that makes the call.
func (c checker) file(add func(syntax.Position, string, ...any), at syntax.Position, k, s string) {
	where := "the project"
	if c.git {
		where = "the module"
		if err := CheckGitPath(s); err != nil {
			add(at, "%s %q: a module's files are paths in its own tree", k, s)
			return
		}
	} else if filepath.IsAbs(s) {
		return
	}
	if fi, err := os.Stat(filepath.Join(c.dir, filepath.FromSlash(s))); err != nil || !fi.Mode().IsRegular() {
		add(at, "%s %q: no such file in %s", k, s, where)
	}
}

// toolsOfCall checks a call of a cmd or pkg operation against the module's
// TOOLS, with the values that are literals (.specs/sidera-module-tools.md §4.1).
func (c checker) toolsOfCall(op string, call *syntax.CallExpr) []string {
	vals, opaque := map[string]starlark.Value{}, map[string]bool{}
	for _, a := range call.Args {
		kw, ok := a.(*syntax.BinaryExpr)
		if !ok || kw.Op != syntax.EQ {
			continue
		}
		id, ok := kw.X.(*syntax.Ident)
		if !ok {
			continue
		}
		k, e := id.Name, kw.Y
		if k == "argv" {
			k = "argv0"
			if p, ok := e.(*syntax.ParenExpr); ok {
				e = p.X
			}
			switch l := e.(type) {
			case *syntax.ListExpr:
				if len(l.List) > 0 {
					e = l.List[0]
				}
			case *syntax.TupleExpr:
				if len(l.List) > 0 {
					e = l.List[0]
				}
			}
		}
		if v, ok := literalValue(e); ok {
			vals[k] = v
		} else {
			opaque[k] = true
		}
	}
	return toolsFindings(c.tools, op, vals, opaque, func(rel string) ([]byte, error) {
		if filepath.IsAbs(rel) {
			return nil, os.ErrNotExist
		}
		return readScript(c.dir, rel)
	})
}

// maxScript caps a script file the TOOLS check reads.
const maxScript = 1 << 20

// readScript reads a script under dir, through no link that leads out.
func readScript(dir, rel string) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	fi, err := root.Stat(rel)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > maxScript {
		return nil, fmt.Errorf("%s: not a regular file of at most 1 MiB", rel)
	}
	return root.ReadFile(rel)
}

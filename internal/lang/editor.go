package lang

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"go.starlark.net/resolve"
	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
)

// Editor answers what an editor asks about the modules of a project, for the
// language server (.specs/sidera-language-server.md §4). It parses the modules
// and never runs them, not even their top level. It is not safe for concurrent
// use.
type Editor struct {
	// Read gives the source of a module by its label, as it is in the editor.
	Read func(label string) ([]byte, error)
	// Tree gives the directory on disk that the src arguments of a module name
	// files in, and whether the module comes from Git.
	Tree func(label string) (dir string, git bool)
	// Reg has the operations of the project's plugins.
	Reg *Registry
	// Fleet tells whether a module is a fleet file, which has other names than
	// a course and loads nothing; nil: none is.
	Fleet func(label string) bool
	// Versions are compared with the REQUIRES of a module.
	Versions Versions

	pages map[string]*page
}

// page is a module as an editor sees it.
type page struct {
	label string
	src   []byte
	*source
	fleet bool // it is a fleet file
	doc   *ModuleDoc
	lines *docReader
	made  map[*syntax.Ident]maker // by its first binding, what gives a name its value
	funcs map[*syntax.DefStmt]*FuncDoc
}

// maker is what gives a name its value: a statement or a clause, and for a
// parameter the function that has it.
type maker struct {
	node  syntax.Node
	param bool
}

// Place is a position in the source of a module.
type Place struct {
	Label     string
	Line, Col int // from 1; columns count characters
}

// The kinds of a Symbol.
const (
	SymbolFunction  = "function"
	SymbolOperation = "operation"
	SymbolNamespace = "namespace"
	SymbolModule    = "module"
	SymbolConstant  = "constant"
	SymbolParameter = "parameter" // of a function, or of a course
	SymbolArgument  = "argument"  // of an operation or of a builtin
	SymbolField     = "field"
	SymbolVariable  = "variable"
	SymbolValue     = "value" // one of an enum
)

// Symbol is what a name stands for.
type Symbol struct {
	Kind, Name string
	// Def is where it is defined; its Label is empty when no source has it.
	Def     Place
	End     int          // the last line of a function
	Builtin bool         // sidera has it, without a load
	Func    *FuncDoc     // of a function
	Op      *Operation   // of an operation
	Ops     []*Operation // of an operation namespace, by name
	Value   *ValueDoc    // of what has a value: its type and its text
	Module  *ModuleDoc   // of a module or of a namespace of builtins

	typ   docType
	first *syntax.Ident // its first binding in the module Def.Label
}

// docType is what is known of a value: the name that the documentation has for
// its type, and what the name does not say.
type docType struct {
	name   string     // host, list[host], result...; "" if nothing is known
	op     *Operation // of a result, or of its output
	space  string     // an operation namespace
	values *ModuleDoc // a namespace of builtins
	params *ModuleDoc // the parameters of a course
}

// Type is the type of the value as the documentation has it, or "".
func (s *Symbol) Type() string { return s.typ.name }

// maxFollow is how many names, calls and modules are followed to find what a
// name stands for: more is a mistake, such as two modules that load each other.
const maxFollow = 32

// page reads a module, and keeps it until its source changes. A name that is
// not defined is no error here: Problems reports it.
func (e *Editor) page(label string) (*page, error) {
	src, err := e.Read(label)
	if err != nil {
		return nil, err
	}
	if p := e.pages[label]; p != nil && bytes.Equal(p.src, src) {
		return p, nil
	}
	p, err := readPage(label, src, e.isFleet(label))
	if err != nil {
		return nil, err
	}
	if e.pages == nil {
		e.pages = map[string]*page{}
	}
	e.pages[label] = p
	return p, nil
}

// isFleet tells whether a module is a fleet file.
func (e *Editor) isFleet(label string) bool { return e.Fleet != nil && e.Fleet(label) }

// known tells whether a module, or a fleet file, has a name without loading it.
func known(label string, fleet bool) func(name string) bool {
	if !fleet {
		return Predeclared(label).Has
	}
	return func(name string) bool {
		docs, err := Builtins()
		return err == nil && documented(docs.FleetFile, name) != nil
	}
}

// readPage parses a module and finds what gives each name its value.
func readPage(label string, src []byte, fleet bool) (*page, error) {
	f, err := fileOptions.Parse(label, src, 0)
	if err != nil {
		return nil, err
	}
	// The names that it cannot bind stay without a binding.
	_ = resolve.File(f, known(label, fleet), starlark.Universe.Has)
	doc, _, err := ReadDocs(label, src)
	if err != nil {
		return nil, err
	}
	p := &page{
		label: label, src: src, fleet: fleet, source: newSource(f), doc: doc, lines: &docReader{lines: sourceLines(src)},
		made: map[*syntax.Ident]maker{}, funcs: map[*syntax.DefStmt]*FuncDoc{},
	}
	make1 := func(to syntax.Expr, m maker) {
		if id, ok := to.(*syntax.Ident); ok {
			if b := key(id); b != nil {
				if _, twice := p.made[b]; !twice {
					p.made[b] = m
				}
			}
		}
	}
	params := func(n syntax.Node, list []syntax.Expr) {
		for _, x := range list {
			make1(parameter(x), maker{n, true})
		}
	}
	syntax.Walk(f, func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.DefStmt:
			make1(n.Name, maker{node: n})
			params(n, n.Params)
		case *syntax.LambdaExpr:
			params(n, n.Params)
		case *syntax.AssignStmt:
			make1(n.LHS, maker{node: n})
		case *syntax.ForStmt:
			make1(n.Vars, maker{node: n})
		case *syntax.ForClause:
			make1(n.Vars, maker{node: n})
		}
		return true
	})
	return p, nil
}

// parameter is the name of a parameter: x of x, x = 1, *x and **x; nil for a
// star alone.
func parameter(x syntax.Expr) *syntax.Ident {
	switch x := x.(type) {
	case *syntax.Ident:
		return x
	case *syntax.BinaryExpr:
		id, _ := x.X.(*syntax.Ident)
		return id
	case *syntax.UnaryExpr:
		id, _ := x.X.(*syntax.Ident)
		return id
	}
	return nil
}

// find gives the nodes from the file down to the first identifier or text for
// which want is true; nil if there is none.
func (p *page) find(want func(syntax.Node) bool) []syntax.Node {
	var at, found []syntax.Node
	syntax.Walk(p.file, func(n syntax.Node) bool {
		if n == nil {
			at = at[:len(at)-1]
			return false
		}
		if found != nil {
			return false
		}
		at = append(at, n)
		switch n.(type) {
		case *syntax.Ident, *syntax.Literal:
			if want(n) {
				found = slices.Clone(at)
			}
		}
		return true
	})
	return found
}

// at gives the nodes down to the name or the text at a place.
func (p *page) at(line, col int) []syntax.Node {
	return p.find(func(n syntax.Node) bool {
		start, end := n.Span()
		after := line > int(start.Line) || line == int(start.Line) && col >= int(start.Col)
		return after && (line < int(end.Line) || line == int(end.Line) && col <= int(end.Col))
	})
}

// At tells what the name at a place stands for, and which text names it: its
// line, its first column and the column after it. It gives nil when there is
// nothing to tell.
func (e *Editor) At(at Place) (s *Symbol, from, to int, err error) {
	p, err := e.page(at.Label)
	if err != nil {
		return nil, 0, 0, err
	}
	path := p.at(at.Line, at.Col)
	if path == nil {
		return nil, 0, 0, nil
	}
	start, end := path[len(path)-1].Span()
	if s = e.symbol(p, path, 0); s == nil || start.Line != end.Line {
		return nil, 0, 0, nil
	}
	return s, int(start.Col), int(end.Col), nil
}

// above is the n-th node over the last one of a path, or nil.
func above(path []syntax.Node, n int) syntax.Node {
	if i := len(path) - 1 - n; i >= 0 {
		return path[i]
	}
	return nil
}

// symbol tells what the last node of a path stands for: a name, or the label
// of a load.
func (e *Editor) symbol(p *page, path []syntax.Node, depth int) *Symbol {
	id, ok := path[len(path)-1].(*syntax.Ident)
	if !ok {
		if l, ok := above(path, 1).(*syntax.LoadStmt); ok {
			return e.module(p, l.ModuleName())
		}
		return nil
	}
	switch over := above(path, 1).(type) {
	case *syntax.LoadStmt:
		for i, from := range over.From {
			if from == id || over.To[i] == id {
				return e.offered(p.to(over.ModuleName()), from.Name, depth+1)
			}
		}
	case *syntax.DotExpr:
		if over.Name == id {
			return e.member(e.typeOf(p, over.X, depth+1), id.Name)
		}
	case *syntax.BinaryExpr:
		if call, ok := above(path, 2).(*syntax.CallExpr); ok && over.Op == syntax.EQ && over.X == id {
			return e.argument(p, call, id.Name, depth+1)
		}
	}
	return e.name(p, id, depth+1)
}

// to is the label of what the module loads as label.
func (p *page) to(label string) string {
	if l, err := inside(p.label, label); err == nil {
		return l
	}
	return label
}

// module describes what a load names.
func (e *Editor) module(p *page, label string) *Symbol {
	label = p.to(label)
	if ns, ok := strings.CutPrefix(label, "@op//"); ok {
		return e.space(ns)
	}
	q, err := e.page(label)
	if err != nil {
		return nil
	}
	return &Symbol{Kind: SymbolModule, Name: label, Def: Place{label, 1, 1}, Module: q.doc}
}

// space describes an operation namespace, or gives nil if no plugin has it.
func (e *Editor) space(ns string) *Symbol {
	if e.Reg == nil || e.Reg.namespaces[ns] == nil {
		return nil
	}
	s := &Symbol{Kind: SymbolNamespace, Name: ns, typ: docType{space: ns}}
	for _, name := range slices.Sorted(maps.Keys(e.Reg.namespaces[ns])) {
		s.Ops = append(s.Ops, e.Reg.namespaces[ns][name])
	}
	return s
}

// offered describes a name of another module, through the values that it gives
// other names in turn. What a module loads it does not offer.
func (e *Editor) offered(label, name string, depth int) *Symbol {
	if depth > maxFollow {
		return nil
	}
	if ns, ok := strings.CutPrefix(label, "@op//"); ok {
		if ns != name {
			return nil
		}
		return e.space(ns)
	}
	p, err := e.page(label)
	if err != nil {
		return nil
	}
	if first := p.names[name]; first != nil {
		return e.name(p, first, depth+1)
	}
	return nil
}

// name describes a name where a module uses it.
func (e *Editor) name(p *page, id *syntax.Ident, depth int) *Symbol {
	if depth > maxFollow {
		return nil
	}
	b := binding(id)
	if b == nil {
		return nil
	}
	if b.First == nil {
		return p.builtin(id.Name)
	}
	if l, ok := p.loads[b.First]; ok {
		return e.offered(p.to(l.label), l.name, depth+1)
	}
	if ns, ok := p.spaces[b.First]; ok {
		return e.space(ns)
	}
	s := &Symbol{Kind: SymbolVariable, Name: id.Name, Def: Place{p.label, int(b.First.NamePos.Line), int(b.First.NamePos.Col)}, first: b.First}
	m, ok := p.made[b.First]
	if !ok {
		return s
	}
	switch n := m.node.(type) {
	case *syntax.DefStmt:
		fn := p.function(n)
		if !m.param {
			_, end := n.Span()
			s.Kind, s.Func, s.End = SymbolFunction, fn, int(end.Line)
			break
		}
		s.Kind = SymbolParameter
		for i := range fn.Args {
			if a := &fn.Args[i]; strings.TrimLeft(a.Name, "*") == id.Name {
				s.Value, s.typ.name = a, a.Type
			}
		}
		// the context of a course or of a test, which has no documentation there
		course := n.Name.Name == DefaultEntry || strings.HasPrefix(n.Name.Name, "test_")
		if s.typ.name == "ctx" || course && s.typ.name == "" && len(fn.Args) > 0 && fn.Args[0].Name == id.Name {
			s.typ = docType{name: "ctx", params: p.doc}
		}
	case *syntax.LambdaExpr:
		s.Kind = SymbolParameter
	case *syntax.AssignStmt:
		if n.Op != syntax.EQ {
			break
		}
		s.typ = e.typeOf(p, n.RHS, depth+1)
		if b.Scope == resolve.Global || p.names[id.Name] == b.First {
			s.Kind = SymbolConstant
			s.Value = &ValueDoc{Name: id.Name, Doc: p.lines.above(int(b.First.NamePos.Line))}
		}
	case *syntax.ForStmt:
		s.typ = element(e.typeOf(p, n.X, depth+1))
	case *syntax.ForClause:
		s.typ = element(e.typeOf(p, n.X, depth+1))
	}
	return s
}

// function reads the documentation of a function, private and inner ones too.
func (p *page) function(n *syntax.DefStmt) *FuncDoc {
	fn := p.funcs[n]
	if fn == nil {
		read := p.lines.function(n)
		p.lines.problems = nil // module show --strict reports them
		fn = &read
		p.funcs[n] = fn
	}
	return fn
}

// builtin describes a name that a module has without loading it.
func (p *page) builtin(name string) *Symbol {
	docs, err := Builtins()
	if err != nil {
		return nil // a test of this package would have found it
	}
	if p.fleet {
		if s := documented(docs.FleetFile, name); s != nil {
			return s
		}
		return &Symbol{Kind: SymbolFunction, Name: name, Builtin: true}
	}
	if ns := docs.Namespaces[name]; ns != nil {
		return &Symbol{Kind: SymbolNamespace, Name: name, Builtin: true, Module: ns, typ: docType{values: ns}}
	}
	if s := documented(docs.Course, name); s != nil {
		return s
	}
	return &Symbol{Kind: SymbolFunction, Name: name, Builtin: true}
}

// documented finds a function or a value in the documentation of builtins.
func documented(d *ModuleDoc, name string) *Symbol {
	for i := range d.Functions {
		if f := &d.Functions[i]; f.Name == name {
			return &Symbol{Kind: SymbolFunction, Name: name, Builtin: true, Func: f}
		}
	}
	for i := range d.Constants {
		if c := &d.Constants[i]; c.Name == name {
			return &Symbol{Kind: SymbolField, Name: name, Builtin: true, Value: c, typ: docType{name: c.Type}}
		}
	}
	return nil
}

// member describes the attribute of a value.
func (e *Editor) member(t docType, name string) *Symbol {
	for _, s := range e.members(t) {
		if s.Name == name {
			return s
		}
	}
	return nil
}

// members describes the attributes of a value, as far as its type is known.
func (e *Editor) members(t docType) []*Symbol {
	var out []*Symbol
	value := func(kind string, v ValueDoc, t docType) {
		out = append(out, &Symbol{Kind: kind, Name: v.Name, Builtin: true, Value: &v, typ: t})
	}
	switch {
	case t.space != "" && e.Reg != nil:
		for _, name := range slices.Sorted(maps.Keys(e.Reg.namespaces[t.space])) {
			out = append(out, &Symbol{Kind: SymbolOperation, Name: name, Op: e.Reg.namespaces[t.space][name]})
		}
		return out
	case t.name == "" && t.op != nil: // r.out
		for _, f := range t.op.Outputs() {
			value(SymbolField, ValueDoc{Name: f.Name, Type: f.Type, Doc: f.Doc}, docType{name: f.Type})
		}
		return out
	case t.name == "" && t.params != nil: // ctx.params
		for _, v := range t.params.Params {
			value(SymbolParameter, v, docType{name: v.Type})
		}
		return out
	}
	d := t.values
	if d == nil {
		docs, err := Builtins()
		if err != nil || docs.Types[t.name] == nil {
			return nil
		}
		d = docs.Types[t.name]
	}
	for _, v := range d.Constants {
		of := docType{name: v.Type}
		switch {
		case v.Name == "out" && t.op != nil:
			of = docType{op: t.op}
		case v.Name == "params" && t.params != nil:
			of = docType{params: t.params}
		}
		value(SymbolField, v, of)
	}
	for i := range d.Functions {
		out = append(out, &Symbol{Kind: SymbolFunction, Name: d.Functions[i].Name, Builtin: true, Func: &d.Functions[i]})
	}
	return out
}

// element is the type of what a loop over a value gives.
func element(t docType) docType {
	if t.name == "hostset" {
		return docType{name: "host"}
	}
	if in, ok := strings.CutPrefix(t.name, "list["); ok {
		return docType{name: strings.TrimSuffix(in, "]"), op: t.op}
	}
	return docType{}
}

// typeOf tells what is known of the value of an expression.
func (e *Editor) typeOf(p *page, x syntax.Expr, depth int) docType {
	if depth > maxFollow {
		return docType{}
	}
	var s *Symbol
	switch x := x.(type) {
	case *syntax.ParenExpr:
		return e.typeOf(p, x.X, depth+1)
	case *syntax.Ident:
		s = e.name(p, x, depth+1)
	case *syntax.DotExpr:
		s = e.member(e.typeOf(p, x.X, depth+1), x.Name.Name)
	case *syntax.IndexExpr:
		return element(e.typeOf(p, x.X, depth+1))
	case *syntax.SliceExpr:
		return e.typeOf(p, x.X, depth+1)
	case *syntax.ListExpr:
		if len(x.List) > 0 {
			return listOf(e.typeOf(p, x.List[0], depth+1))
		}
	case *syntax.Comprehension:
		if !x.Curly {
			return listOf(e.typeOf(p, x.Body, depth+1))
		}
	case *syntax.CallExpr:
		fn := e.callee(p, x, depth+1)
		switch {
		case fn == nil:
		case fn.Op != nil:
			return docType{name: "result", op: fn.Op}
		case fn.Func != nil && fn.Func.Returns != nil:
			return plainType(docType{name: fn.Func.Returns.Type})
		}
	case *syntax.Literal:
		if x.Token == syntax.STRING {
			return docType{name: "string"}
		}
	}
	if s == nil {
		return docType{}
	}
	return plainType(s.typ)
}

// plainType is a type without the optional around it: what a value has when it
// is there.
func plainType(t docType) docType {
	if in, ok := strings.CutPrefix(t.name, "optional["); ok {
		t.name = strings.TrimSuffix(in, "]")
	}
	return t
}

// listOf is the type of a list of t, or nothing if t is not known.
func listOf(t docType) docType {
	if t.name == "" {
		return docType{}
	}
	return docType{name: "list[" + t.name + "]", op: t.op}
}

// callee describes the function of a call.
func (e *Editor) callee(p *page, call *syntax.CallExpr, depth int) *Symbol {
	switch fn := call.Fn.(type) {
	case *syntax.Ident:
		return e.name(p, fn, depth+1)
	case *syntax.DotExpr:
		return e.member(e.typeOf(p, fn.X, depth+1), fn.Name.Name)
	}
	return nil
}

// optionDocs say what the options of every operation do.
var optionDocs = []ValueDoc{
	{Name: "_become", Type: "any", Doc: "True to run as root, or the name of a user to run as"},
	{Name: "_name", Type: "string", Doc: "a label for the call in the output and the events"},
	{Name: "_timeout", Type: "duration", Doc: "the deadline of the operation, such as 30s"},
}

// arguments describes what a function or an operation takes by name.
func arguments(fn *Symbol) []*Symbol {
	var out []*Symbol
	add := func(v ValueDoc) {
		out = append(out, &Symbol{Kind: SymbolArgument, Name: v.Name, Builtin: true, Value: &v, typ: docType{name: v.Type}})
	}
	switch {
	case fn == nil:
	case fn.Op != nil:
		for _, f := range fn.Op.Inputs() {
			add(ValueDoc{Name: f.Name, Type: f.Type, Default: f.Default, Required: f.Default == "" && !strings.HasPrefix(f.Type, "optional["), Doc: f.Doc})
		}
		for _, o := range optionDocs {
			add(o)
		}
	case fn.Func != nil:
		for _, a := range fn.Func.Args {
			if !strings.HasPrefix(a.Name, "*") {
				add(a)
			}
		}
	}
	return out
}

// argument describes an argument that a call gives by name.
func (e *Editor) argument(p *page, call *syntax.CallExpr, name string, depth int) *Symbol {
	for _, a := range arguments(e.callee(p, call, depth)) {
		if a.Name == name {
			return a
		}
	}
	return nil
}

// Outline describes the functions and the values at the top level of a module,
// private ones too, in the order of the file.
func (e *Editor) Outline(label string) ([]*Symbol, error) {
	p, err := e.page(label)
	if err != nil {
		return nil, err
	}
	var out []*Symbol
	for _, first := range p.names {
		if s := e.name(p, first, 0); s != nil {
			out = append(out, s)
		}
	}
	slices.SortFunc(out, func(a, b *Symbol) int {
		return cmp.Or(cmp.Compare(a.Def.Line, b.Def.Line), cmp.Compare(a.Def.Col, b.Def.Col))
	})
	return out, nil
}

// Span is a text of a module on one line, and what it is.
type Span struct {
	Place
	Len    int // in characters
	Symbol *Symbol
}

// Names lists the names in a module that stand for something known, in the
// order of the file.
func (e *Editor) Names(label string) ([]Span, error) {
	p, err := e.page(label)
	if err != nil {
		return nil, err
	}
	var (
		out  []Span
		path []syntax.Node
		seen = map[*syntax.Ident]*Symbol{} // by its first binding
	)
	syntax.Walk(p.file, func(n syntax.Node) bool {
		if n == nil {
			path = path[:len(path)-1]
			return false
		}
		path = append(path, n)
		id, ok := n.(*syntax.Ident)
		if !ok {
			return true
		}
		var s *Symbol
		// a name that is not a part of something else means the same everywhere
		alone := false
		switch over := above(path, 1).(type) {
		case *syntax.LoadStmt:
		case *syntax.DotExpr:
			alone = over.X == id
		case *syntax.BinaryExpr:
			alone = over.Op != syntax.EQ
		default:
			alone = key(id) != nil
		}
		if s = seen[key(id)]; !alone || s == nil {
			if s = e.symbol(p, path, 0); alone {
				seen[key(id)] = s
			}
		}
		if s != nil {
			out = append(out, Span{Place{label, int(id.NamePos.Line), int(id.NamePos.Col)}, len([]rune(id.Name)), s})
		}
		return true
	})
	slices.SortStableFunc(out, func(a, b Span) int {
		return cmp.Or(cmp.Compare(a.Line, b.Line), cmp.Compare(a.Col, b.Col))
	})
	// load("...", "x") names x twice in the tree, and once in the text
	return slices.CompactFunc(out, func(a, b Span) bool { return a.Place == b.Place }), nil
}

// References lists where the modules labels name what is at a place, its
// definition included. A module that does not parse is left out. It ends early
// with ctx, whose error it gives.
func (e *Editor) References(ctx context.Context, at Place, labels []string) ([]Span, error) {
	s, _, _, err := e.At(at)
	if err != nil || s == nil || s.Def.Label == "" || s.first == nil {
		return nil, err
	}
	p, err := e.page(s.Def.Label)
	if err != nil {
		return nil, err
	}
	if p.names[s.Name] != s.first { // nothing outside the module sees it
		labels = nil
	}
	if !slices.Contains(labels, s.Def.Label) {
		labels = append([]string{s.Def.Label}, labels...)
	}
	var out []Span
	for _, label := range labels {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		names, err := e.Names(label)
		if err != nil {
			continue
		}
		for _, n := range names {
			if n.Symbol.Def == s.Def && n.Symbol.Name == s.Name {
				out = append(out, n)
			}
		}
	}
	return out, nil
}

// Problem is something wrong in a module.
type Problem struct {
	Line, Col int
	Text      string
	Warning   bool // it does not stop a run
}

// Problems reports what is wrong with a module, as course preflight does,
// without running it: what only running its top level would show is missing.
func (e *Editor) Problems(label string) ([]Problem, error) {
	src, err := e.Read(label)
	if err != nil {
		return nil, err
	}
	at := func(pos syntax.Position, format string, args ...any) Problem {
		return Problem{Line: int(pos.Line), Col: int(pos.Col), Text: fmt.Sprintf(format, args...)}
	}
	f, err := fileOptions.Parse(label, src, 0)
	if err != nil {
		var se syntax.Error
		if errors.As(err, &se) {
			return []Problem{at(se.Pos, "%s", se.Msg)}, nil
		}
		return []Problem{{Line: 1, Col: 1, Text: err.Error()}}, nil
	}
	var out []Problem
	if err := resolve.File(f, known(label, e.isFleet(label)), starlark.Universe.Has); err != nil {
		var list resolve.ErrorList
		if !errors.As(err, &list) {
			return []Problem{{Line: 1, Col: 1, Text: err.Error()}}, nil
		}
		for _, r := range list {
			out = append(out, at(r.Pos, "%s", r.Msg))
		}
	}
	if e.isFleet(label) {
		for _, st := range f.Stmts {
			if l, ok := st.(*syntax.LoadStmt); ok {
				out = append(out, at(l.Load, "a fleet file cannot load modules"))
			}
		}
		return out, nil
	}
	p := &page{label: label}
	requires := syntax.Position{Line: 1, Col: 1}
	for _, st := range f.Stmts {
		switch st := st.(type) {
		case *syntax.LoadStmt:
			out = append(out, e.loadProblems(p, st)...)
		case *syntax.AssignStmt:
			if id, ok := st.LHS.(*syntax.Ident); ok && id.Name == "REQUIRES" {
				requires = id.NamePos
			}
		}
	}
	file := strings.TrimPrefix(label, "//")
	c := checker{reg: e.Reg, checked: checkedModule(file), spaces: func(from, name string) string {
		if s := e.offered(p.to(from), name, 0); s != nil {
			return s.typ.space
		}
		return ""
	}}
	c.dir, c.git = e.Tree(label)
	c.warn = func(msg string) { out = append(out, Problem{Line: 1, Col: 1, Text: msg, Warning: true}) }
	if t, err := ReadTools(file, src); err == nil {
		c.tools = t
	} else {
		out = append(out, Problem{Line: 1, Col: 1, Text: err.Error()})
	}
	for _, x := range c.findings(f, file, src) {
		out = append(out, at(x.pos, "%s", x.msg))
	}
	var misfit *Incompatible
	if errors.As(e.Versions.Check(strings.TrimPrefix(label, "//"), src, false), &misfit) {
		for _, m := range misfit.Problems {
			out = append(out, at(requires, "%s", m))
		}
	}
	slices.SortStableFunc(out, func(a, b Problem) int {
		return cmp.Or(cmp.Compare(a.Line, b.Line), cmp.Compare(a.Col, b.Col))
	})
	return out, nil
}

// loadProblems reports what a load names and does not get.
func (e *Editor) loadProblems(p *page, l *syntax.LoadStmt) []Problem {
	var out []Problem
	add := func(pos syntax.Position, format string, args ...any) {
		out = append(out, Problem{Line: int(pos.Line), Col: int(pos.Col), Text: fmt.Sprintf(format, args...)})
	}
	label := p.to(l.ModuleName())
	if ns, ok := strings.CutPrefix(label, "@op//"); ok {
		if e.space(ns) == nil {
			add(l.Module.TokenPos, "no plugin of the project provides the operation namespace %q", ns)
			return out
		}
		for _, from := range l.From {
			if from.Name != ns {
				add(from.NamePos, "%s offers %q only", label, ns)
			}
		}
		return out
	}
	q, err := e.page(label)
	if err != nil {
		var se syntax.Error
		if errors.As(err, &se) {
			add(l.Module.TokenPos, "%s does not parse: %s", label, err)
		} else {
			add(l.Module.TokenPos, "%s", err)
		}
		return out
	}
	names := q.offers()
	for _, from := range l.From {
		if !slices.Contains(names, from.Name) {
			add(from.NamePos, "%s has no %s%s", label, from.Name, suggest(from.Name, names))
		}
	}
	return out
}

// offers lists the names that other modules may load: those that the top level
// binds, but for the ones that begin with _.
func (p *page) offers() []string {
	var out []string
	add := func(id *syntax.Ident) {
		if id != nil && !strings.HasPrefix(id.Name, "_") && !slices.Contains(out, id.Name) {
			out = append(out, id.Name)
		}
	}
	for _, st := range p.file.Stmts {
		syntax.Walk(st, func(n syntax.Node) bool {
			switch n := n.(type) {
			case *syntax.DefStmt:
				add(n.Name)
				return false
			case *syntax.AssignStmt:
				targets(n.LHS, add)
			case *syntax.ForStmt:
				targets(n.Vars, add)
			}
			return true
		})
	}
	slices.Sort(out)
	return out
}

// targets calls add for each name that an assignment to x binds.
func targets(x syntax.Expr, add func(*syntax.Ident)) {
	switch x := x.(type) {
	case *syntax.Ident:
		add(x)
	case *syntax.ParenExpr:
		targets(x.X, add)
	case *syntax.TupleExpr:
		for _, y := range x.List {
			targets(y, add)
		}
	case *syntax.ListExpr:
		for _, y := range x.List {
			targets(y, add)
		}
	}
}

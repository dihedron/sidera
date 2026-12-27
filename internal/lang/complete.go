package lang

import (
	"cmp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"go.starlark.net/resolve"
	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
)

// cursor marks, in a repaired text, where somebody is writing. It is a name,
// or the end of one, so that the text parses.
const cursor = "sidera__cursor"

// scanBrackets finds what is open at the end of a text: the brackets, as the
// text that closes them, and the quotes of a string. In a comment, comment is
// true.
func scanBrackets(s string) (closers, quote string, comment bool) {
	var open []byte
	for i := 0; i < len(s); {
		switch c := s[i]; c {
		case '#':
			n := strings.IndexByte(s[i:], '\n')
			if n < 0 {
				return "", "", true
			}
			i += n
		case '"', '\'':
			q := s[i : i+1]
			if strings.HasPrefix(s[i:], strings.Repeat(q, 3)) {
				q = strings.Repeat(q, 3)
			}
			i += len(q)
			for closed := false; !closed; {
				switch {
				case i >= len(s):
					return closing(open), q, false
				case s[i] == '\\':
					i += 2
				case strings.HasPrefix(s[i:], q):
					i, closed = i+len(q), true
				case s[i] == '\n' && len(q) == 1: // it was never closed
					closed = true
				default:
					i++
				}
			}
		case '(':
			open, i = append(open, ')'), i+1
		case '[':
			open, i = append(open, ']'), i+1
		case '{':
			open, i = append(open, '}'), i+1
		case ')', ']', '}':
			if len(open) > 0 {
				open = open[:len(open)-1]
			}
			i++
		default:
			i++
		}
	}
	return closing(open), "", false
}

// closing is the text that closes brackets, the last one first.
func closing(open []byte) string {
	out := slices.Clone(open)
	slices.Reverse(out)
	return string(out)
}

// repair makes a text that parses of one that somebody is writing, with
// cursor in the name or the string at offset at. What follows on the line, or
// after it, may be lost. It gives nil when it cannot, as in a comment.
func repair(label, text string, at int, fleet bool) *page {
	if at < 0 || at > len(text) {
		return nil
	}
	before, after := text[:at], text[at:]
	closers, quote, comment := scanBrackets(before)
	if comment {
		return nil
	}
	whole := after
	if quote == "" { // the rest of the name under the cursor
		whole = strings.TrimLeftFunc(after, func(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) })
	}
	rest := ""
	if n := strings.IndexByte(after, '\n'); n >= 0 {
		rest = after[n:]
	}
	closed := before + cursor + quote + closers
	tries := []string{before + cursor + whole, closed + rest, closed + ":" + rest, closed, closed + ": pass"}
	if quote != "" && closers == ")" { // load("//web
		tries = append(tries, before+cursor+quote+`, "x")`+rest, before+cursor+quote+`, "x")`)
	}
	for _, src := range tries {
		if p, err := readPage(label, []byte(src), fleet); err == nil && p.written() != nil {
			return p
		}
	}
	return nil
}

// written gives the nodes down to the cursor.
func (p *page) written() []syntax.Node {
	return p.find(func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.Ident:
			return strings.Contains(n.Name, cursor)
		case *syntax.Literal:
			s, ok := n.Value.(string)
			return ok && strings.Contains(s, cursor)
		}
		return false
	})
}

// Complete proposes what may be written at an offset of the text of a module:
// attributes, arguments and values of a call, names in scope, and in a load
// the modules in labels and the names that a module offers. prefix is what is
// written already; the proposals begin with anything.
func (e *Editor) Complete(label, text string, at int, labels func() []string) (out []*Symbol, prefix string) {
	p := repair(label, text, at, e.isFleet(label))
	if p == nil {
		return nil, ""
	}
	path := p.written()
	if lit, ok := path[len(path)-1].(*syntax.Literal); ok {
		prefix, _, _ = strings.Cut(lit.Value.(string), cursor)
		return e.completeText(p, path, labels), prefix
	}
	id := path[len(path)-1].(*syntax.Ident)
	prefix, _, _ = strings.Cut(id.Name, cursor)
	switch over := above(path, 1).(type) {
	case *syntax.LoadStmt: // the name of a load is an identifier in the tree
		return e.offers(p.to(over.ModuleName())), prefix
	case *syntax.DotExpr:
		if over.Name == id {
			return e.members(e.typeOf(p, over.X, 0)), prefix
		}
	case *syntax.DefStmt:
		return nil, "" // the name of a function or of a parameter
	case *syntax.CallExpr:
		if over.Fn != id {
			given := map[string]bool{}
			for _, a := range over.Args {
				if b, ok := a.(*syntax.BinaryExpr); ok && b.Op == syntax.EQ {
					given[parameterName(b)] = true
				}
			}
			for _, a := range arguments(e.callee(p, over, 0)) {
				if !given[a.Name] {
					out = append(out, a)
				}
			}
		}
	}
	return append(out, e.scope(p, path, label)...), prefix
}

// parameterName is the name of a parameter or of an argument, or "".
func parameterName(x syntax.Expr) string {
	if id := parameter(x); id != nil {
		return id.Name
	}
	return ""
}

// completeText proposes what a string may hold: a label or a name in a load,
// or a value of an enum.
func (e *Editor) completeText(p *page, path []syntax.Node, labels func() []string) []*Symbol {
	lit := path[len(path)-1]
	switch over := above(path, 1).(type) {
	case *syntax.LoadStmt:
		if over.Module == lit {
			var out []*Symbol
			for _, l := range labels() {
				out = append(out, &Symbol{Kind: SymbolModule, Name: l})
			}
			return out
		}
	case *syntax.BinaryExpr:
		call, ok := above(path, 2).(*syntax.CallExpr)
		if !ok || over.Op != syntax.EQ || over.Y != lit {
			return nil
		}
		fn := e.callee(p, call, 0)
		if fn == nil || fn.Op == nil {
			return nil
		}
		var out []*Symbol
		for _, v := range fn.Op.values(parameterName(over)) {
			out = append(out, &Symbol{Kind: SymbolValue, Name: v})
		}
		return out
	}
	return nil
}

// values are those that an argument of the operation may have, if they are
// listed.
func (o *Operation) values(arg string) []string {
	if o.in == nil {
		return nil
	}
	for t := o.in.types[arg]; t != nil; t = t.elem {
		if t.kind == "enum" {
			return t.values
		}
	}
	return nil
}

// offers proposes the names of the module from, for a load.
func (e *Editor) offers(from string) []*Symbol {
	if ns, ok := strings.CutPrefix(from, "@op//"); ok {
		if s := e.space(ns); s != nil {
			return []*Symbol{s}
		}
		return nil
	}
	q, err := e.page(from)
	if err != nil {
		return nil
	}
	var out []*Symbol
	for _, n := range q.offers() {
		if s := e.offered(from, n, 0); s != nil {
			out = append(out, s)
		}
	}
	return out
}

// scope lists the names that the module can use at the end of a path: the
// variables of the functions and the clauses around it, the top level, and
// what every module has. label is the module as it was when it last parsed,
// since a repaired text may have lost its end.
func (e *Editor) scope(p *page, path []syntax.Node, label string) []*Symbol {
	var (
		out  []*Symbol
		seen = map[string]bool{}
	)
	add := func(s *Symbol) {
		if s != nil && !seen[s.Name] && !strings.Contains(s.Name, cursor) {
			seen[s.Name] = true
			out = append(out, s)
		}
	}
	for i := len(path) - 1; i > 0; i-- {
		switch path[i].(type) {
		case *syntax.DefStmt, *syntax.LambdaExpr, *syntax.Comprehension:
			for _, first := range p.within(path[i]) {
				add(e.name(p, first, 0))
			}
		}
	}
	top := []*page{p}
	if last, err := e.page(label); err == nil {
		top = append(top, last)
	}
	for _, q := range top {
		for _, first := range q.top() {
			if s := e.name(q, first, 0); s != nil {
				named := *s // under the name that it has here
				named.Name = first.Name
				add(&named)
			}
		}
	}
	if docs, err := Builtins(); p.fleet && err == nil {
		for _, f := range docs.FleetFile.Functions {
			add(p.builtin(f.Name))
		}
	}
	for name := range Predeclared(label) {
		if !p.fleet {
			add(p.builtin(name))
		}
	}
	for name := range starlark.Universe {
		add(p.builtin(name))
	}
	slices.SortStableFunc(out, func(a, b *Symbol) int { return cmp.Compare(a.Name, b.Name) })
	return out
}

// within lists the first bindings of the names that a function or a
// comprehension binds itself.
func (p *page) within(n syntax.Node) []*syntax.Ident {
	var out []*syntax.Ident
	add := func(id *syntax.Ident) {
		if b := binding(id); b != nil && b.First == id && b.Scope != resolve.Global {
			out = append(out, id)
		}
	}
	syntax.Walk(n, func(m syntax.Node) bool {
		switch m := m.(type) {
		case *syntax.DefStmt:
			if m != n {
				add(m.Name)
				return false
			}
		case *syntax.LambdaExpr, *syntax.Comprehension:
			return m == n
		case *syntax.Ident:
			add(m)
		}
		return true
	})
	return out
}

// top lists the first bindings of the names at the top level, those of the
// loads included.
func (p *page) top() []*syntax.Ident {
	var out []*syntax.Ident
	for _, first := range p.names {
		out = append(out, first)
	}
	for first := range p.loads {
		out = append(out, first)
	}
	for first := range p.spaces {
		out = append(out, first)
	}
	return out
}

// Call is a call that somebody is writing.
type Call struct {
	Func *Symbol
	Name string // as the call has it
	Args []*Symbol
	// Active is the index in Args of the argument under the cursor, or -1.
	Active int
}

// CallAt describes the innermost call around an offset of the text of a
// module, or gives nil.
func (e *Editor) CallAt(label, text string, at int) *Call {
	p := repair(label, text, at, e.isFleet(label))
	if p == nil {
		return nil
	}
	path := p.written()
	for i := len(path) - 2; i >= 0; i-- {
		call, ok := path[i].(*syntax.CallExpr)
		if !ok || path[i+1] == syntax.Node(call.Fn) {
			continue
		}
		fn := e.callee(p, call, 0)
		if fn == nil || fn.Op == nil && fn.Func == nil {
			return nil
		}
		out := &Call{Func: fn, Name: fn.Name, Args: arguments(fn), Active: -1}
		if fn.Op != nil {
			out.Name = fn.Op.Name()
			out.Args = slices.DeleteFunc(out.Args, func(a *Symbol) bool { return strings.HasPrefix(a.Name, "_") })
		}
		n := slices.IndexFunc(call.Args, func(a syntax.Expr) bool { return a == path[i+1] })
		if b, ok := path[i+1].(*syntax.BinaryExpr); ok && b.Op == syntax.EQ {
			name := parameterName(b)
			out.Active = slices.IndexFunc(out.Args, func(a *Symbol) bool { return a.Name == name })
		} else if fn.Op == nil && n < len(out.Args) {
			out.Active = n
		}
		return out
	}
	return nil
}

// Offset is the byte offset of a place in a text, whose columns count
// characters from 1. Beyond the end of a line it is the end of the line.
func Offset(text string, line, col int) int {
	at := 0
	for ; line > 1; line-- {
		n := strings.IndexByte(text[at:], '\n')
		if n < 0 {
			return len(text)
		}
		at += n + 1
	}
	for ; col > 1 && at < len(text) && text[at] != '\n'; col-- {
		_, n := utf8.DecodeRuneInString(text[at:])
		at += n
	}
	return at
}

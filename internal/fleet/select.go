package fleet

import (
	"errors"
	"fmt"
	"math"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The selection language of spec §5, side-effect free:
//
//	expr    = or
//	or      = and { "or" and }
//	and     = unary { "and" unary }
//	unary   = "not" unary | "(" expr ")" | atom
//	atom    = "group:" NAME | "host:" GLOB | "var:" IDENT test
//	test    = ("==" | "!=") value | "in" "[" [ value { "," value } ] "]" | "exists"
//	value   = STRING | NUMBER | "true" | "false"
//
// Strings are single- or double-quoted; numbers compare as numbers whatever
// their spelling (80 == 80.0). A missing variable equals nothing, so != and
// "not" select the hosts that lack it.

var errEmpty = errors.New("empty selection expression")

// maxDepth bounds nesting, so no expression can exhaust the stack.
const maxDepth = 64

// Expr is a parsed selection.
type Expr interface {
	// Match says whether a host is selected.
	Match(*Host) bool
	// String is the canonical spelling, which parses to an equal expression.
	String() string
	prec() int // 1 or, 2 and, 3 not and atoms
}

// Parse reads a selection expression.
func Parse(s string) (Expr, error) {
	p := &parser{lex: lexer{src: s}}
	if strings.TrimSpace(s) == "" {
		return nil, fmt.Errorf("selection: %w", errEmpty)
	}
	if err := p.advance(); err != nil {
		return nil, err
	}
	e, err := p.or(0)
	if err != nil {
		return nil, err
	}
	if p.tok.kind != tEOF {
		return nil, p.errorf("unexpected %s after a complete expression", p.tok)
	}
	return e, nil
}

type parser struct {
	lex lexer
	tok token
}

// advance reads the next token into tok.
func (p *parser) advance() error {
	t, err := p.lex.next()
	if err != nil {
		return err
	}
	p.tok = t
	return nil
}

func (p *parser) errorf(format string, args ...any) error {
	return fmt.Errorf("selection: column %d: %s", p.tok.pos+1, fmt.Sprintf(format, args...))
}

func (p *parser) keyword(k string) bool { return p.tok.kind == tWord && p.tok.text == k }

// or parses terms joined by or, which binds less than and.
func (p *parser) or(depth int) (Expr, error) {
	first, err := p.and(depth)
	if err != nil {
		return nil, err
	}
	terms := []Expr{first}
	for p.keyword("or") {
		if err := p.advance(); err != nil {
			return nil, err
		}
		next, err := p.and(depth)
		if err != nil {
			return nil, err
		}
		terms = append(terms, next)
	}
	if len(terms) == 1 {
		return first, nil
	}
	return flattenOr(terms), nil
}

// and parses terms joined by and, which binds less than not.
func (p *parser) and(depth int) (Expr, error) {
	first, err := p.unary(depth)
	if err != nil {
		return nil, err
	}
	terms := []Expr{first}
	for p.keyword("and") {
		if err := p.advance(); err != nil {
			return nil, err
		}
		next, err := p.unary(depth)
		if err != nil {
			return nil, err
		}
		terms = append(terms, next)
	}
	if len(terms) == 1 {
		return first, nil
	}
	return flattenAnd(terms), nil
}

// unary parses a not, an expression in parentheses or an atom. depth is
// limited, as an expression may come from a user of the web application and
// each level takes stack.
func (p *parser) unary(depth int) (Expr, error) {
	if depth >= maxDepth {
		return nil, p.errorf("the expression is nested too deep (more than %d levels)", maxDepth)
	}
	switch {
	case p.keyword("not"):
		if err := p.advance(); err != nil {
			return nil, err
		}
		x, err := p.unary(depth + 1)
		if err != nil {
			return nil, err
		}
		return notExpr{x}, nil
	case p.tok.kind == tLParen:
		if err := p.advance(); err != nil {
			return nil, err
		}
		x, err := p.or(depth + 1)
		if err != nil {
			return nil, err
		}
		if p.tok.kind != tRParen {
			return nil, p.errorf("missing ) before %s", p.tok)
		}
		if err := p.advance(); err != nil {
			return nil, err
		}
		return x, nil
	case p.tok.kind == tAtom:
		return p.atom()
	case p.tok.kind == tEOF:
		return nil, p.errorf("unexpected end of the expression")
	default:
		return nil, p.errorf("expected group:, host: or var: but found %s", p.tok)
	}
}

// atom parses group:NAME, host:PATTERN, or var:NAME with its comparison: ==,
// !=, in [...] or exists. Names are checked here, so that a mistake is found
// before any host is matched.
func (p *parser) atom() (Expr, error) {
	t := p.tok
	kind, arg, _ := strings.Cut(t.text, ":")
	if arg == "" {
		return nil, p.errorf("%s: needs a name", kind)
	}
	switch kind {
	case "group":
		if !namePattern.MatchString(arg) {
			return nil, p.errorf("invalid group name %q", arg)
		}
		return groupExpr(arg), p.advance()
	case "host":
		if _, err := path.Match(arg, ""); err != nil {
			return nil, p.errorf("invalid host pattern %q", arg)
		}
		return hostExpr(arg), p.advance()
	}
	if !identPattern.MatchString(arg) {
		return nil, p.errorf("invalid variable name %q", arg)
	}
	if err := p.advance(); err != nil {
		return nil, err
	}
	switch {
	case p.keyword("exists"):
		return varExpr{name: arg, op: "exists"}, p.advance()
	case p.tok.kind == tEq || p.tok.kind == tNe:
		op := p.tok.text
		if err := p.advance(); err != nil {
			return nil, err
		}
		v, err := p.value()
		if err != nil {
			return nil, err
		}
		return varExpr{name: arg, op: op, values: []literal{v}}, nil
	case p.keyword("in"):
		if err := p.advance(); err != nil {
			return nil, err
		}
		if p.tok.kind != tLBrack {
			return nil, p.errorf("expected [ after in, found %s", p.tok)
		}
		if err := p.advance(); err != nil {
			return nil, err
		}
		var values []literal
		for p.tok.kind != tRBrack {
			if len(values) > 0 {
				if p.tok.kind != tComma {
					return nil, p.errorf("expected , or ] in the list, found %s", p.tok)
				}
				if err := p.advance(); err != nil {
					return nil, err
				}
			}
			v, err := p.value()
			if err != nil {
				return nil, err
			}
			values = append(values, v)
		}
		return varExpr{name: arg, op: "in", values: values}, p.advance()
	default:
		return nil, p.errorf("var:%s needs ==, !=, in or exists, found %s", arg, p.tok)
	}
}

// value parses what a variable is compared with: a string in quotes, a
// number, true or false.
func (p *parser) value() (literal, error) {
	t := p.tok
	var v literal
	switch {
	case t.kind == tString:
		v = literal{s: t.text, kind: 's'}
	case t.kind == tNumber:
		v = literal{n: t.num, kind: 'n'}
	case p.keyword("true"), p.keyword("false"):
		v = literal{b: t.text == "true", kind: 'b'}
	default:
		return literal{}, p.errorf("expected a value (a quoted string, a number, true or false), found %s", t)
	}
	return v, p.advance()
}

// flattenOr and flattenAnd merge nested terms of the same operator:
// a or (b or c) is a or b or c.
func flattenOr(terms []Expr) Expr {
	var out orExpr
	for _, t := range terms {
		if same, ok := t.(orExpr); ok {
			out = append(out, same...)
		} else {
			out = append(out, t)
		}
	}
	return out
}

// flattenAnd joins an and inside an and into one, so that expressions that
// mean the same print the same.
func flattenAnd(terms []Expr) Expr {
	var out andExpr
	for _, t := range terms {
		if same, ok := t.(andExpr); ok {
			out = append(out, same...)
		} else {
			out = append(out, t)
		}
	}
	return out
}

type orExpr []Expr

// Match is true if one of the terms matches.
func (e orExpr) Match(h *Host) bool {
	for _, t := range e {
		if t.Match(h) {
			return true
		}
	}
	return false
}

func (e orExpr) String() string { return join([]Expr(e), " or ", 1) }
func (e orExpr) prec() int      { return 1 }

type andExpr []Expr

// Match is true if all the terms match.
func (e andExpr) Match(h *Host) bool {
	for _, t := range e {
		if !t.Match(h) {
			return false
		}
	}
	return true
}

func (e andExpr) String() string { return join([]Expr(e), " and ", 2) }
func (e andExpr) prec() int      { return 2 }

// join prints terms, parenthesizing those that bind looser than the operator.
func join(terms []Expr, sep string, prec int) string {
	parts := make([]string, len(terms))
	for i, t := range terms {
		parts[i] = paren(t, prec)
	}
	return strings.Join(parts, sep)
}

// paren writes an expression inside one of precedence prec, in parentheses if
// it would be read otherwise without them.
func paren(e Expr, prec int) string {
	if e.prec() <= prec && e.prec() < 3 {
		return "(" + e.String() + ")"
	}
	return e.String()
}

type notExpr struct{ x Expr }

func (e notExpr) Match(h *Host) bool { return !e.x.Match(h) }
func (e notExpr) String() string     { return "not " + paren(e.x, 2) }
func (e notExpr) prec() int          { return 3 }

type groupExpr string

func (e groupExpr) Match(h *Host) bool { return slices.Contains(h.Groups, string(e)) }
func (e groupExpr) String() string     { return "group:" + string(e) }
func (e groupExpr) prec() int          { return 3 }

type hostExpr string

func (e hostExpr) Match(h *Host) bool {
	ok, err := path.Match(string(e), h.Name)
	return err == nil && ok
}
func (e hostExpr) String() string { return "host:" + string(e) }
func (e hostExpr) prec() int      { return 3 }

type literal struct {
	kind byte // 's', 'n' or 'b'
	s    string
	n    float64
	b    bool
}

// String writes the literal as an expression has it.
func (l literal) String() string {
	switch l.kind {
	case 's':
		return strconv.Quote(l.s)
	case 'n':
		return strconv.FormatFloat(l.n, 'g', -1, 64)
	default:
		return strconv.FormatBool(l.b)
	}
}

// equals compares the literal with the value of a variable. Types are not
// converted, but for integers and floats, which are both numbers: "1" is not
// 1.
func (l literal) equals(v any) bool {
	switch x := v.(type) {
	case string:
		return l.kind == 's' && l.s == x
	case bool:
		return l.kind == 'b' && l.b == x
	case int64:
		return l.kind == 'n' && l.n == float64(x)
	case float64:
		return l.kind == 'n' && l.n == x
	}
	return false
}

type varExpr struct {
	name   string
	op     string // ==, !=, in, exists
	values []literal
}

// Match compares the variable of a host. A host without the variable matches
// != and nothing else.
func (e varExpr) Match(h *Host) bool {
	v, ok := h.Vars[e.name]
	switch e.op {
	case "exists":
		return ok
	case "!=":
		return !ok || !e.values[0].equals(v)
	default: // == and in
		if !ok {
			return false
		}
		for _, l := range e.values {
			if l.equals(v) {
				return true
			}
		}
		return false
	}
}

// String writes the comparison as an expression has it.
func (e varExpr) String() string {
	switch e.op {
	case "exists":
		return "var:" + e.name + " exists"
	case "in":
		parts := make([]string, len(e.values))
		for i, l := range e.values {
			parts[i] = l.String()
		}
		return "var:" + e.name + " in [" + strings.Join(parts, ", ") + "]"
	default:
		return "var:" + e.name + " " + e.op + " " + e.values[0].String()
	}
}

func (e varExpr) prec() int { return 3 }

// --- lexer ---

type kind int

const (
	tEOF kind = iota
	tLParen
	tRParen
	tLBrack
	tRBrack
	tComma
	tEq
	tNe
	tWord
	tString
	tNumber
	tAtom
)

type token struct {
	kind kind
	text string
	num  float64
	pos  int
}

// String is the token as an error names it.
func (t token) String() string {
	if t.kind == tEOF {
		return "the end"
	}
	return strconv.Quote(t.text)
}

type lexer struct {
	src string
	pos int
}

func (l *lexer) errorf(pos int, format string, args ...any) error {
	return fmt.Errorf("selection: column %d: %s", pos+1, fmt.Sprintf(format, args...))
}

// next reads a token, skipping blanks. An atom, such as host:web*, goes to
// the next blank or parenthesis, as patterns hold characters that are tokens
// elsewhere, such as [.
func (l *lexer) next() (token, error) {
	for l.pos < len(l.src) && (l.src[l.pos] == ' ' || l.src[l.pos] == '\t' || l.src[l.pos] == '\n' || l.src[l.pos] == '\r') {
		l.pos++
	}
	start := l.pos
	if l.pos >= len(l.src) {
		return token{kind: tEOF, pos: start}, nil
	}
	rest := l.src[l.pos:]
	single := map[byte]kind{'(': tLParen, ')': tRParen, '[': tLBrack, ']': tRBrack, ',': tComma}
	switch {
	case single[rest[0]] != 0:
		l.pos++
		return token{kind: single[rest[0]], text: rest[:1], pos: start}, nil
	case strings.HasPrefix(rest, "=="), strings.HasPrefix(rest, "!="):
		l.pos += 2
		k := tEq
		if rest[0] == '!' {
			k = tNe
		}
		return token{kind: k, text: rest[:2], pos: start}, nil
	case rest[0] == '"' || rest[0] == '\'':
		return l.quoted(start)
	case rest[0] >= '0' && rest[0] <= '9' || (rest[0] == '-' || rest[0] == '+') && len(rest) > 1 && rest[1] >= '0' && rest[1] <= '9':
		return l.number(start)
	case strings.HasPrefix(rest, "group:"), strings.HasPrefix(rest, "host:"), strings.HasPrefix(rest, "var:"):
		end := l.pos
		for end < len(l.src) && !isSpace(l.src[end]) && l.src[end] != '(' && l.src[end] != ')' {
			end++
		}
		l.pos = end
		return token{kind: tAtom, text: l.src[start:end], pos: start}, nil
	}
	r, _ := utf8.DecodeRuneInString(rest)
	if unicode.IsLetter(r) || r == '_' {
		end := l.pos
		for end < len(l.src) {
			r, size := utf8.DecodeRuneInString(l.src[end:])
			if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' && r != '-' && r != '.' {
				break
			}
			end += size
		}
		l.pos = end
		return token{kind: tWord, text: l.src[start:end], pos: start}, nil
	}
	return token{}, l.errorf(start, "unexpected character %q", r)
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

// quoted reads a string: double-quoted with Go escapes, or single-quoted
// with \' and \\ only.
func (l *lexer) quoted(start int) (token, error) {
	q := l.src[start]
	i := start + 1
	for i < len(l.src) && l.src[i] != q {
		if l.src[i] == '\\' {
			i++
		}
		i++
	}
	if i >= len(l.src) {
		return token{}, l.errorf(start, "unterminated string")
	}
	raw := l.src[start : i+1]
	l.pos = i + 1
	if q == '"' {
		s, err := strconv.Unquote(raw)
		if err != nil {
			return token{}, l.errorf(start, "invalid string %s", raw)
		}
		return token{kind: tString, text: s, pos: start}, nil
	}
	body := raw[1 : len(raw)-1]
	var b strings.Builder
	for j := 0; j < len(body); j++ {
		if body[j] == '\\' && j+1 < len(body) && (body[j+1] == '\'' || body[j+1] == '\\') {
			j++
		}
		b.WriteByte(body[j])
	}
	return token{kind: tString, text: b.String(), pos: start}, nil
}

// number reads a number that starts at start, with its sign, fraction and
// exponent. One that a float cannot hold is an error.
func (l *lexer) number(start int) (token, error) {
	end := start + 1
	for end < len(l.src) && strings.IndexByte("0123456789.eE+-", l.src[end]) >= 0 {
		end++
	}
	text := l.src[start:end]
	n, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsInf(n, 0) || math.IsNaN(n) {
		return token{}, l.errorf(start, "invalid number %q", text)
	}
	l.pos = end
	return token{kind: tNumber, text: text, num: n, pos: start}, nil
}

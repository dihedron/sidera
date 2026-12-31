package lang

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
)

// ModuleDoc is the documentation of a module, read from its source without
// running it (.specs/sidera-language-server.md §2).
type ModuleDoc struct {
	Summary   string     `json:"summary"` // the first line of Text
	Text      string     `json:"text"`
	Params    []ValueDoc `json:"params"`    // of a course: its PARAMS
	Constants []ValueDoc `json:"constants"` // the public ones, with a name and a text only
	Functions []FuncDoc  `json:"functions"` // the public ones, in the order of the file
}

// FuncDoc is the documentation of a function.
type FuncDoc struct {
	Name      string `json:"name"`
	Signature string `json:"signature"` // stop(lx, name, force = False)
	Line      int    `json:"line"`
	Summary   string `json:"summary"`
	// Text is the whole docstring as it is written, without its indentation;
	// the other fields are its parts.
	Text       string     `json:"text"`
	Args       []ValueDoc `json:"args"`
	Returns    *ValueDoc  `json:"returns,omitempty"`
	Fails      string     `json:"fails,omitempty"`
	Example    string     `json:"example,omitempty"`
	Operations []Use      `json:"operations"` // that it may run; ReadDocs leaves it empty
}

// ValueDoc is the documentation of a value: a parameter, a constant or a
// result. What does not apply is empty.
type ValueDoc struct {
	Name     string `json:"name,omitempty"`
	Type     string `json:"type,omitempty"`
	Default  string `json:"default,omitempty"` // as the source writes it
	Required bool   `json:"required,omitempty"`
	Doc      string `json:"doc"`
}

// DocProblem is documentation that is missing or cannot be read.
type DocProblem struct {
	Line int
	Text string
}

// docSections are the sections of a docstring, in the order they come in.
var docSections = []string{"Args", "Returns", "Fails", "Example"}

var (
	docHeader = regexp.MustCompile(`^([A-Z][a-z]+):$`)
	docArg    = regexp.MustCompile(`^(\*{0,2}[A-Za-z_][A-Za-z0-9_]*) \(([^()]+)\):(?: (.*))?$`)
)

// maxExampleArgs is the number of parameters that a public function may have
// without an example.
const maxExampleArgs = 2

// docReader reads the documentation of one module, and collects what is wrong
// with it.
type docReader struct {
	lines    []string // of the source
	problems []DocProblem
}

// sourceLines splits a source where the parser does: a carriage return ends a
// line too, alone or before a line feed.
func sourceLines(src []byte) []string {
	return strings.Split(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(string(src)), "\n")
}

// ReadDocs reads the documentation of a module, and lists what is missing from
// it or malformed: a module, a public function, each of its parameters and its
// result, a parameter of the course and a public constant all need a text, and
// a private function at least a docstring.
func ReadDocs(rel string, src []byte) (*ModuleDoc, []DocProblem, error) {
	f, err := fileOptions.Parse(rel, src, 0)
	if err != nil {
		return nil, nil, err
	}
	r := &docReader{lines: sourceLines(src)}
	d := &ModuleDoc{Params: []ValueDoc{}, Constants: []ValueDoc{}, Functions: []FuncDoc{}}
	if text, line := docstring(f.Stmts); text == "" {
		r.problem(1, "the module has no docstring")
	} else {
		d.Text, d.Summary = text, r.summary(text, line, "the module")
	}
	for _, st := range f.Stmts {
		switch st := st.(type) {
		case *syntax.DefStmt:
			if fn := r.function(st); !strings.HasPrefix(fn.Name, "_") {
				d.Functions = append(d.Functions, fn)
			}
		case *syntax.AssignStmt:
			id, ok := st.LHS.(*syntax.Ident)
			switch {
			case !ok || strings.HasPrefix(id.Name, "_") || id.Name == "REQUIRES" || id.Name == "TOOLS":
			case id.Name == "PARAMS":
				d.Params = r.params(st.RHS)
			default:
				line := int(id.NamePos.Line)
				text := r.above(line)
				if text == "" {
					r.problem(line, "the constant %s has no comment above it", id.Name)
				}
				d.Constants = append(d.Constants, ValueDoc{Name: id.Name, Doc: text})
			}
		}
	}
	slices.SortStableFunc(r.problems, func(a, b DocProblem) int { return a.Line - b.Line })
	return d, r.problems, nil
}

// OperationDoc is the documentation of an operation in its parts. Its
// arguments and its output are in its schemas, so it has the sections Fails
// and Example only.
type OperationDoc struct {
	Summary string // the first line
	Text    string // the paragraphs after it
	Fails   string
	Example string
}

// ReadOperationDoc reads the documentation of an operation, and lists what is
// malformed; the lines count from 1.
func ReadOperationDoc(name, doc string) (OperationDoc, []DocProblem) {
	r := &docReader{}
	fn := FuncDoc{Name: name, Text: strings.TrimSpace(strings.ReplaceAll(doc, "\r\n", "\n"))}
	summary := r.summary(fn.Text, 1, name)
	for _, s := range r.sections(&fn, 1) {
		if s == "Args:" || s == "Returns:" {
			r.problem(1, "%s: an operation has no section %s its schema has the documentation", name, s)
		}
	}
	text := strings.TrimPrefix(fn.Text, summary)
	for i, l := range strings.SplitAfter(text, "\n") {
		if docHeader.MatchString(strings.TrimSuffix(l, "\n")) {
			text = strings.Join(strings.SplitAfter(text, "\n")[:i], "")
			break
		}
	}
	return OperationDoc{Summary: summary, Text: strings.TrimSpace(text), Fails: fn.Fails, Example: fn.Example}, r.problems
}

// problem adds a problem at a line of the source.
func (r *docReader) problem(line int, format string, args ...any) {
	r.problems = append(r.problems, DocProblem{line, fmt.Sprintf(format, args...)})
}

// aboutCourse is what a course says of itself, in a sentence and in full: the
// docstring of its module, and ahead of it that of the function which is run, if
// that is not main or the module says nothing. A file that does not parse says
// nothing here: the check of the course has the error.
func aboutCourse(rel string, src []byte, entry string) (summary, text string) {
	d, _, err := ReadDocs(rel, src)
	if err != nil {
		return "", ""
	}
	i := slices.IndexFunc(d.Functions, func(f FuncDoc) bool { return f.Name == entry })
	if i < 0 || d.Functions[i].Text == "" || entry == DefaultEntry && d.Text != "" {
		return d.Summary, d.Text
	}
	fn := d.Functions[i]
	lines := strings.Split(fn.Text, "\n")
	if end := slices.IndexFunc(lines, docHeader.MatchString); end >= 0 {
		lines = lines[:end]
	}
	return fn.Summary, strings.TrimSpace(strings.TrimSpace(strings.Join(lines, "\n")) + "\n\n" + d.Text)
}

// docstring is the string that the statements begin with, without its
// indentation, and the line where it begins; "" if there is none.
func docstring(body []syntax.Stmt) (string, int) {
	if len(body) == 0 {
		return "", 0
	}
	x, ok := body[0].(*syntax.ExprStmt)
	if !ok {
		return "", 0
	}
	lit, ok := x.X.(*syntax.Literal)
	if !ok || lit.Token != syntax.STRING {
		return "", 0
	}
	first, rest, _ := strings.Cut(strings.ReplaceAll(lit.Value.(string), "\r\n", "\n"), "\n")
	text := strings.TrimSpace(first)
	if rest = strings.TrimRight(dedent(rest), " \n"); rest != "" {
		text += "\n" + rest
	}
	return text, int(lit.TokenPos.Line)
}

// dedent takes the indentation that all the lines have from each of them.
func dedent(s string) string {
	lines, least := strings.Split(s, "\n"), -1
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " ")
		if n := len(l) - len(strings.TrimLeft(l, " ")); lines[i] != "" && (least < 0 || n < least) {
			least = n
		}
	}
	for i, l := range lines {
		if l != "" {
			lines[i] = l[least:]
		}
	}
	return strings.Join(lines, "\n")
}

// summary is the first line of a docstring. It stands alone in lists, so it is
// a whole sentence, and nothing follows it but an empty line.
func (r *docReader) summary(text string, line int, what string) string {
	lines := strings.Split(text, "\n")
	switch {
	case !strings.HasSuffix(lines[0], "."):
		r.problem(line, "%s: the first line of its docstring must be a sentence that ends with a full stop", what)
	case len(lines) > 1 && lines[1] != "":
		r.problem(line+1, "%s: the first line of its docstring must have an empty line after it", what)
	}
	return lines[0]
}

// function reads the documentation of a function and compares it with its
// parameters and its body.
func (r *docReader) function(def *syntax.DefStmt) FuncDoc {
	line := int(def.Def.Line)
	fn := FuncDoc{Name: def.Name.Name, Line: line, Args: []ValueDoc{}, Operations: []Use{}}
	var given []string // the parameters as Signature has them
	for _, p := range def.Params {
		v := ValueDoc{}
		switch p := p.(type) {
		case *syntax.Ident:
			v.Name, v.Required = p.Name, true
			given = append(given, p.Name)
		case *syntax.BinaryExpr: // name = default
			v.Name, v.Default = p.X.(*syntax.Ident).Name, r.text(p.Y)
			given = append(given, v.Name+" = "+v.Default)
		case *syntax.UnaryExpr: // *args, **kwargs, or * alone
			v.Name = p.Op.String()
			if id, ok := p.X.(*syntax.Ident); ok {
				v.Name += id.Name
			}
			given = append(given, v.Name)
			if v.Name == "*" {
				continue
			}
		}
		fn.Args = append(fn.Args, v)
	}
	fn.Signature = fn.Name + "(" + strings.Join(given, ", ") + ")"

	text, at := docstring(def.Body)
	if text == "" {
		r.problem(line, "%s has no docstring", fn.Name)
		return fn
	}
	fn.Text, fn.Summary = text, r.summary(text, at, fn.Name)
	has := r.sections(&fn, at)

	if strings.HasPrefix(fn.Name, "_") {
		return fn
	}
	if fn.Name != DefaultEntry { // its parameters are those of the course
		for _, a := range fn.Args {
			if a.Doc == "" && !slices.Contains(has, a.Name) {
				r.problem(line, "%s: Args does not have the parameter %s", fn.Name, a.Name)
			}
		}
		if len(fn.Args) > maxExampleArgs && !slices.Contains(has, "Example:") {
			r.problem(line, "%s: a function of more than %d parameters needs an Example", fn.Name, maxExampleArgs)
		}
	}
	if returns(def.Body) && !slices.Contains(has, "Returns:") {
		r.problem(line, "%s: it returns a value, and has no Returns", fn.Name)
	}
	return fn
}

// sections reads the sections of the docstring of fn, which begins at a line
// of the source. It gives the names of the sections, with a colon, and of the
// parameters that are there, well written or not, so that nothing is
// reported twice.
func (r *docReader) sections(fn *FuncDoc, at int) (has []string) {
	lines := strings.Split(fn.Text, "\n")
	last := -1
	for i := 1; i < len(lines); i++ {
		m := docHeader.FindStringSubmatch(lines[i])
		if m == nil {
			if last >= 0 && lines[i] != "" {
				r.problem(at+i, "%s: text after the sections: indent it, or put it before Args", fn.Name)
			}
			continue
		}
		name, start := m[1], i+1
		for i+1 < len(lines) && (lines[i+1] == "" || lines[i+1][0] == ' ') {
			i++
		}
		n := slices.Index(docSections, name)
		if n < 0 {
			r.problem(at+start-1, "%s: unknown section %s: want one of %s", fn.Name, name, strings.Join(docSections, ", "))
			continue
		}
		if n <= last {
			r.problem(at+start-1, "%s: the section %s is repeated or out of order: want %s", fn.Name, name, strings.Join(docSections, ", "))
		}
		last = max(last, n)
		has = append(has, name+":")
		body := strings.TrimRight(dedent(strings.Join(lines[start:i+1], "\n")), "\n")
		if body == "" {
			r.problem(at+start-1, "%s: the section %s is empty", fn.Name, name)
			continue
		}
		switch name {
		case "Args":
			has = append(has, r.args(fn, body, at+start)...)
		case "Returns":
			fn.Returns = r.returned(fn, body, at+start)
		case "Fails":
			fn.Fails = joined(body)
		case "Example":
			fn.Example = body
			if _, err := fileOptions.Parse("example", body, 0); err != nil {
				r.problem(at+start, "%s: the example is not Starlark: %v", fn.Name, err)
			}
		}
	}
	return has
}

// args reads the section Args into the parameters of fn, and gives the names
// it has.
func (r *docReader) args(fn *FuncDoc, body string, at int) (has []string) {
	var doc *string // where a line that goes on belongs
	line := map[string]int{}
	for i, l := range strings.Split(body, "\n") {
		if l == "" || l[0] == ' ' {
			if doc != nil && l != "" {
				*doc = strings.TrimSpace(*doc + " " + strings.TrimSpace(l))
			}
			continue
		}
		doc = nil
		m := docArg.FindStringSubmatch(l)
		if m == nil {
			r.problem(at+i, "%s: want \"name (type): what it is\", got %q", fn.Name, l)
			name, _, _ := strings.Cut(l, ":")
			name, _, _ = strings.Cut(name, " ")
			has = append(has, name)
			continue
		}
		n := slices.IndexFunc(fn.Args, func(a ValueDoc) bool { return a.Name == m[1] })
		if n < 0 {
			r.problem(at+i, "%s: Args has %s, which is not a parameter", fn.Name, m[1])
			continue
		}
		if slices.Contains(has, m[1]) {
			r.problem(at+i, "%s: Args has %s twice", fn.Name, m[1])
		}
		has, line[m[1]] = append(has, m[1]), at+i
		a := &fn.Args[n]
		if err := checkDocType(m[2]); err != nil {
			r.problem(at+i, "%s: the type of %s: %v", fn.Name, m[1], err)
		}
		a.Type, a.Doc = m[2], m[3]
		doc = &a.Doc
	}
	for _, a := range fn.Args {
		if n, ok := line[a.Name]; ok && a.Doc == "" {
			r.problem(n, "%s: Args says nothing about %s", fn.Name, a.Name)
		}
	}
	return has
}

// returned reads the section Returns: a type, a colon and a text.
func (r *docReader) returned(fn *FuncDoc, body string, at int) *ValueDoc {
	typ, doc, ok := strings.Cut(joined(body), ": ")
	if !ok {
		r.problem(at, "%s: Returns: want \"type: what it is\"", fn.Name)
		return &ValueDoc{Doc: joined(body)}
	}
	if err := checkDocType(typ); err != nil {
		r.problem(at, "%s: the type of Returns: %v", fn.Name, err)
	}
	return &ValueDoc{Type: typ, Doc: doc}
}

// joined is a text without its line ends; paragraphs stay apart.
func joined(s string) string {
	paragraphs := strings.Split(s, "\n\n")
	for i, p := range paragraphs {
		paragraphs[i] = strings.Join(strings.Fields(p), " ")
	}
	return strings.Join(paragraphs, "\n\n")
}

// docTypes are the types that documentation has beyond those of a schema:
// values that only a course handles.
var docTypes = []string{"any", "approval", "call", "ctx", "dict", "endpoint", "error", "fleet", "function", "future", "host", "hostset", "match", "outcome", "perhost", "result", "struct", "tuple"}

// checkDocType refuses a text that is not a type: one of a schema, of
// docTypes, or a name with a capital letter, which is a record of a module.
func checkDocType(s string) error {
	p := &typeParser{s: s}
	if err := p.docType(0); err != nil {
		return err
	}
	if p.skip(); p.i < len(p.s) {
		return fmt.Errorf("unexpected %q in %q", p.s[p.i:], s)
	}
	return nil
}

// docType goes past one type, with the types inside it.
func (p *typeParser) docType(depth int) error {
	if depth > 16 {
		return fmt.Errorf("nested too deep")
	}
	start := p.i
	w := p.word()
	switch {
	case w == "list" || w == "optional" || w == "map":
		if err := p.expect('['); err != nil {
			return err
		}
		if w == "map" {
			if k := p.word(); k != "string" {
				return fmt.Errorf("map keys are strings: map[string, T]")
			}
			if err := p.expect(','); err != nil {
				return err
			}
		}
		if err := p.docType(depth + 1); err != nil {
			return err
		}
		return p.expect(']')
	case slices.Contains(docTypes, w) || w != "" && w[0] >= 'A' && w[0] <= 'Z':
		return nil
	}
	p.i = start
	_, err := p.parse(depth)
	return err
}

// returns says whether the body of a function gives a value back: a return of
// something other than None, outside the functions inside it.
func returns(body []syntax.Stmt) bool {
	found := false
	for _, st := range body {
		syntax.Walk(st, func(n syntax.Node) bool {
			switch n := n.(type) {
			case *syntax.DefStmt:
				return false
			case *syntax.ReturnStmt:
				id, ok := n.Result.(*syntax.Ident)
				found = found || n.Result != nil && (!ok || id.Name != "None")
			}
			return !found
		})
	}
	return found
}

// above is the comment on the lines right above a line of the source.
func (r *docReader) above(line int) string {
	first := line - 1 // the lines count from 1
	for first > 0 && strings.HasPrefix(r.lines[first-1], "#") {
		first--
	}
	var out []string
	for _, l := range r.lines[first : line-1] {
		out = append(out, strings.TrimSpace(strings.TrimLeft(l, "#")))
	}
	return strings.TrimSpace(strings.Join(out, " "))
}

// text is an expression as the source writes it, on one line.
func (r *docReader) text(e syntax.Expr) string {
	start, end := e.Span()
	var out []string
	for n := start.Line; n <= end.Line && int(n) <= len(r.lines); n++ {
		l := []rune(r.lines[n-1])
		from, to := 0, len(l)
		if n == end.Line {
			to = min(to, int(end.Col)-1)
		}
		if n == start.Line {
			from = min(to, int(start.Col)-1)
		}
		out = append(out, strings.TrimSpace(string(l[from:to])))
	}
	return strings.Join(out, " ")
}

// params reads the parameters of a course from the call of params() that
// PARAMS is. What the call computes cannot be read, and is a problem.
func (r *docReader) params(e syntax.Expr) []ValueDoc {
	out := []ValueDoc{}
	start, _ := e.Span()
	call, ok := e.(*syntax.CallExpr)
	if !ok {
		r.problem(int(start.Line), "PARAMS is not a call of params(): its documentation cannot be read")
		return out
	}
	for _, a := range call.Args {
		at, _ := a.Span()
		kw, ok := a.(*syntax.BinaryExpr)
		var p *syntax.CallExpr
		if ok && kw.Op == syntax.EQ {
			p, _ = kw.Y.(*syntax.CallExpr)
		}
		if p == nil {
			r.problem(int(at.Line), "PARAMS: want name = param.type(...): its documentation cannot be read")
			continue
		}
		v := ValueDoc{Name: kw.X.(*syntax.Ident).Name, Required: true}
		if dot, ok := p.Fn.(*syntax.DotExpr); ok {
			v.Type = dot.Name.Name
		}
		for _, o := range p.Args {
			kw, ok := o.(*syntax.BinaryExpr)
			if !ok || kw.Op != syntax.EQ {
				continue
			}
			switch kw.X.(*syntax.Ident).Name {
			case "default":
				v.Default, v.Required = r.text(kw.Y), false
			case "enum":
				v.Type = "enum{" + strings.NewReplacer("[", "", "]", "", `"`, "", " ", "").Replace(r.text(kw.Y)) + "}"
			case "of":
				v.Type = "list[" + strings.Trim(r.text(kw.Y), `"`) + "]"
			case "doc":
				s, _ := literalValue(kw.Y)
				doc, _ := starlark.AsString(s)
				v.Doc = strings.TrimSpace(doc)
			}
		}
		if v.Doc == "" {
			r.problem(int(at.Line), "PARAMS: the parameter %s has no doc", v.Name)
		}
		out = append(out, v)
	}
	return out
}

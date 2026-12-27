package lsp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dihedron/sidera/internal/lang"
)

const (
	// answerTime is what a request may take: an editor asks at each key.
	answerTime = 5 * time.Second
	// openTime is what a project may take to open, its plugins included.
	openTime = 30 * time.Second
	// quietTime is how long nothing must come before the diagnostics are made.
	quietTime = 150 * time.Millisecond
	// maxItems is how many proposals a completion has.
	maxItems = 1000
)

// Options are those of a Server.
type Options struct {
	Version string
	Log     *slog.Logger // never on the output, which has the protocol
}

// document is a text that the editor has open.
type document struct {
	uri     string
	version int
	text    string // its lines end with a line feed
	file    string // "" when it is not a file
	project *project
	label   string // in the project
}

// server is one session with an editor. All but the reading of the messages
// happens in one goroutine, since lang.Editor serves one request at a time.
type server struct {
	Options
	out      io.Writer
	folders  []string
	docs     map[string]*document
	projects map[string]*project // by root; one that cannot be opened has no editor
	ready    bool                // initialize has come
	ending   bool                // shutdown has come

	mu      sync.Mutex
	pending map[string]context.CancelFunc // the requests not yet answered, by ID
}

// job is a message with the context of its request.
type job struct {
	message
	ctx  context.Context
	fail error // the reading has ended
}

// errExit is the end that the editor asked for.
var errExit = errors.New("exit")

// Serve speaks the protocol on in and out until the editor says exit, in ends
// or ctx does. An editor that ends without a shutdown first is an error. A read
// of in that is under way when Serve returns is left alone: the caller is about
// to end the process, or closes in.
func Serve(ctx context.Context, in io.Reader, out io.Writer, o Options) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s := &server{Options: o, out: out, docs: map[string]*document{}, projects: map[string]*project{}, pending: map[string]context.CancelFunc{}}
	defer func() {
		for _, p := range s.projects {
			p.close()
		}
	}()
	jobs := make(chan job, 256)
	go s.read(ctx, in, jobs)
	quiet := time.NewTimer(quietTime)
	quiet.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-quiet.C:
			if err := s.diagnose(ctx); err != nil {
				return err
			}
		case j := <-jobs:
			if errors.Is(j.fail, io.EOF) && s.ending {
				return nil
			}
			if j.fail != nil {
				return fmt.Errorf("the editor: %w", j.fail)
			}
			changed, err := s.handle(ctx, j)
			if errors.Is(err, errExit) {
				if !s.ending {
					return errors.New("the editor: exit without shutdown")
				}
				return nil
			}
			if err != nil {
				return err
			}
			if changed {
				quiet.Reset(quietTime)
			}
		}
	}
}

// read gives the messages to jobs, and stops the requests that the editor
// takes back while others are answered.
func (s *server) read(ctx context.Context, in io.Reader, jobs chan<- job) {
	r := bufio.NewReaderSize(in, maxHeaders)
	for {
		j := job{ctx: ctx}
		body, err := readBody(r)
		if err != nil {
			j.fail = err
		} else if err := json.Unmarshal(body, &j.message); err != nil {
			j.message = message{} // answered as a request that is none
		}
		if j.Method == "$/cancelRequest" {
			var p struct {
				ID json.RawMessage `json:"id"`
			}
			if json.Unmarshal(j.Params, &p) == nil {
				s.mu.Lock()
				if stop := s.pending[string(p.ID)]; stop != nil {
					stop()
				}
				s.mu.Unlock()
			}
			continue
		}
		if j.ID != nil && j.Method != "" {
			var stop context.CancelFunc
			j.ctx, stop = context.WithCancel(ctx)
			s.mu.Lock()
			s.pending[string(j.ID)] = stop
			s.mu.Unlock()
		}
		select {
		case jobs <- j:
		case <-ctx.Done():
			return
		}
		if j.fail != nil {
			return
		}
	}
}

// handle does what a message says, and answers it if it is a request. changed
// tells that the diagnostics may be others now. An error ends the server.
func (s *server) handle(ctx context.Context, j job) (changed bool, err error) {
	if j.ID == nil {
		if j.Method == "" {
			return false, s.reply(json.RawMessage("null"), nil, &rpcError{codeInvalidRequest, "not a message of JSON-RPC"})
		}
		return s.notified(ctx, j)
	}
	if j.Method == "" {
		return false, nil // the answer to a request, and the server makes none
	}
	defer func() {
		s.mu.Lock()
		if stop := s.pending[string(j.ID)]; stop != nil {
			stop()
			delete(s.pending, string(j.ID))
		}
		s.mu.Unlock()
	}()
	rctx, stop := context.WithTimeout(j.ctx, answerTime)
	defer stop()
	var result any
	if err = rctx.Err(); err == nil {
		result, err = s.safely(rctx, j)
	}
	if e := rctx.Err(); e != nil { // what it found is not all
		err = &rpcError{codeCancelled, "the request was cancelled"}
		if errors.Is(e, context.DeadlineExceeded) {
			err = &rpcError{codeInternal, "the request took too long"}
		}
	}
	return false, s.reply(j.ID, result, err)
}

// safely answers a request. A mistake of the server that would end it is an
// error of the request: the texts of the editor are still there for the next.
func (s *server) safely(ctx context.Context, j job) (result any, err error) {
	defer func() {
		if r := recover(); r != nil {
			s.Log.ErrorContext(ctx, "a request failed", "method", j.Method, "panic", r)
			result, err = nil, &rpcError{codeInternal, "internal error, see the log of the server"}
		}
	}()
	return s.answer(ctx, j)
}

// reply sends the answer to a request.
func (s *server) reply(id json.RawMessage, result any, err error) error {
	a := answer{Version: "2.0", ID: id}
	if err != nil {
		if !errors.As(err, &a.Error) {
			a.Error = &rpcError{codeInternal, err.Error()}
		}
		return write(s.out, a)
	}
	if a.Result, err = json.Marshal(result); err != nil {
		return err
	}
	return write(s.out, a)
}

// notify sends a notification.
func (s *server) notify(method string, params any) error {
	b, err := json.Marshal(params)
	if err != nil {
		return err
	}
	return write(s.out, message{Version: "2.0", Method: method, Params: b})
}

// notified does what a notification says. One that is not known, or that makes
// no sense, is left alone, as the protocol wants.
func (s *server) notified(ctx context.Context, j job) (changed bool, err error) {
	if j.Method == "exit" {
		return false, errExit
	}
	if !s.ready || s.ending {
		return false, nil
	}
	bad := func(err error) (bool, error) {
		s.Log.WarnContext(ctx, "a notification makes no sense", "method", j.Method, "error", err)
		return false, nil
	}
	switch j.Method {
	case "textDocument/didOpen":
		var p openParams
		if err := json.Unmarshal(j.Params, &p); err != nil {
			return bad(err)
		}
		s.forget(p.TextDocument.URI)
		d := &document{uri: p.TextDocument.URI, version: p.TextDocument.Version, text: normal(p.TextDocument.Text), file: fileOf(p.TextDocument.URI)}
		s.docs[d.uri] = d
		return true, s.attach(ctx, d)
	case "textDocument/didChange":
		var p changeParams
		if err := json.Unmarshal(j.Params, &p); err != nil {
			return bad(err)
		}
		d := s.docs[p.TextDocument.URI]
		if d == nil || len(p.ContentChanges) == 0 {
			return bad(errors.New("no such text is open, or no change"))
		}
		d.version, d.text = p.TextDocument.Version, normal(p.ContentChanges[len(p.ContentChanges)-1].Text)
		if d.project != nil {
			d.project.texts[d.label] = d.text
		}
		return true, nil
	case "textDocument/didClose":
		var p openParams
		if err := json.Unmarshal(j.Params, &p); err != nil {
			return bad(err)
		}
		if s.docs[p.TextDocument.URI] == nil {
			return false, nil
		}
		s.forget(p.TextDocument.URI)
		return true, s.notify("textDocument/publishDiagnostics", diagnosticsParams{URI: p.TextDocument.URI, Diagnostics: []diagnostic{}})
	case "textDocument/didSave", "workspace/didChangeWatchedFiles":
		return true, nil
	}
	return false, nil
}

// forget closes a text.
func (s *server) forget(uri string) {
	if d := s.docs[uri]; d != nil {
		if d.project != nil {
			delete(d.project.texts, d.label)
		}
		delete(s.docs, uri)
	}
}

// attach finds the project of a text and the label it has there. It opens the
// project if it is new, or if the files that it was made from have changed.
func (s *server) attach(ctx context.Context, d *document) error {
	if d.file == "" {
		return nil
	}
	root := rootOf(d.file, s.folders)
	p := s.projects[root]
	if p == nil || p.state != stateOf(root) {
		if err := s.open(ctx, root); err != nil {
			return err
		}
		for _, o := range s.docs { // those of the project as it was, too
			if o == d || p != nil && o.project == p {
				s.place(ctx, o, s.projects[root])
			}
		}
		return nil
	}
	if d.project != p {
		s.place(ctx, d, p)
	}
	return nil
}

// open opens the project at root, in the place of the one there was. What does
// not work is told to the person, once.
func (s *server) open(ctx context.Context, root string) error {
	ctx, stop := context.WithTimeout(ctx, openTime)
	defer stop()
	if old := s.projects[root]; old != nil {
		old.close()
	}
	state := stateOf(root)
	p, err := openProject(ctx, root)
	if err != nil {
		p = &project{root: root, state: state, warning: err.Error()}
	}
	s.projects[root] = p
	if p.warning == "" {
		return nil
	}
	s.Log.WarnContext(ctx, "the project is not complete", "root", root, "error", p.warning)
	return s.notify("window/showMessage", map[string]any{"type": 2, "message": "sidera: " + clean(p.warning)})
}

// place gives a text to a project, under its label.
func (s *server) place(ctx context.Context, d *document, p *project) {
	d.project, d.label = nil, ""
	if p.editor == nil {
		return
	}
	label, err := p.label(d.file)
	if err != nil {
		s.Log.WarnContext(ctx, "a text has no project", "file", d.file, "error", err)
		return
	}
	d.project, d.label = p, label
	p.texts[label] = d.text
}

// document is the open text that a request is about, or nil when nothing is
// known of it. Its project reads until ctx ends.
func (s *server) document(ctx context.Context, uri string) (*document, error) {
	d := s.docs[uri]
	if d == nil {
		return nil, &rpcError{codeInvalidParams, "no such text is open"}
	}
	if err := s.attach(ctx, d); err != nil {
		return nil, err
	}
	if d.project == nil {
		return nil, nil
	}
	d.project.ctx = ctx
	return d, nil
}

// diagnose sends the diagnostics of all open texts: a change in one module may
// break another.
func (s *server) diagnose(ctx context.Context) error {
	uris := make([]string, 0, len(s.docs))
	for uri := range s.docs {
		uris = append(uris, uri)
	}
	slices.Sort(uris)
	for _, uri := range uris {
		if err := s.diagnoseOne(ctx, uri); err != nil {
			return err
		}
	}
	return nil
}

// diagnoseOne sends the diagnostics of one text. Those of a text that takes too
// long stay as they are.
func (s *server) diagnoseOne(ctx context.Context, uri string) (err error) {
	ctx, stop := context.WithTimeout(ctx, answerTime)
	defer stop()
	defer func() {
		if r := recover(); r != nil {
			s.Log.ErrorContext(ctx, "the diagnostics failed", "uri", uri, "panic", r)
			err = nil
		}
	}()
	d, err := s.document(ctx, uri)
	if err != nil || d == nil {
		return err
	}
	found, err := d.project.editor.Problems(d.label)
	if ctx.Err() != nil {
		s.Log.WarnContext(ctx, "no diagnostics", "uri", uri, "error", ctx.Err())
		return nil
	}
	if err != nil {
		found = []lang.Problem{{Line: 1, Col: 1, Text: err.Error()}}
	}
	text := split(d.text)
	out := diagnosticsParams{URI: uri, Version: &d.version, Diagnostics: []diagnostic{}}
	for _, p := range found {
		severity := severityError
		if p.Warning {
			severity = severityWarning
		}
		out.Diagnostics = append(out.Diagnostics, diagnostic{Range: text.word(p.Line, p.Col), Severity: severity, Source: "sidera", Message: clean(p.Text)})
	}
	return s.notify("textDocument/publishDiagnostics", out)
}

// answer gives the result of a request.
func (s *server) answer(ctx context.Context, j job) (any, error) {
	switch {
	case j.Method == "initialize" && !s.ready:
		var p initializeParams
		if err := decode(j.Params, &p); err != nil {
			return nil, err
		}
		return s.initialize(p), nil
	case !s.ready:
		return nil, &rpcError{codeNotInitialized, "the first request is initialize"}
	case s.ending || j.Method == "initialize":
		return nil, &rpcError{codeInvalidRequest, "not at this point of the session"}
	case j.Method == "shutdown":
		s.ending = true
		return nil, nil
	}
	does, ok := map[string]func(context.Context, *document, referenceParams) (any, error){
		"textDocument/hover":               s.hover,
		"textDocument/completion":          s.completion,
		"textDocument/signatureHelp":       s.signatureHelp,
		"textDocument/definition":          s.definition,
		"textDocument/references":          s.references,
		"textDocument/documentSymbol":      s.symbols,
		"textDocument/semanticTokens/full": s.tokens,
	}[j.Method]
	if !ok {
		return nil, &rpcError{codeNotFound, "no such method: " + j.Method}
	}
	var p referenceParams // the others are a part of these
	if err := decode(j.Params, &p); err != nil {
		return nil, err
	}
	d, err := s.document(ctx, p.TextDocument.URI)
	if err != nil || d == nil {
		return nil, err
	}
	return does(ctx, d, p)
}

// decode reads the parameters of a request.
func decode(b json.RawMessage, to any) error {
	if err := json.Unmarshal(bytes.TrimSpace(b), to); err != nil {
		return &rpcError{codeInvalidParams, err.Error()}
	}
	return nil
}

// initialize begins the session, and says what the server does.
func (s *server) initialize(p initializeParams) any {
	s.ready = true
	uris := []string{p.RootURI}
	for _, f := range p.WorkspaceFolders {
		uris = append(uris, f.URI)
	}
	for _, u := range uris {
		if f := fileOf(u); f != "" {
			s.folders = append(s.folders, f)
		}
	}
	return map[string]any{
		"serverInfo": map[string]string{"name": "sidera", "version": s.Version},
		"capabilities": map[string]any{
			"positionEncoding":       "utf-16",
			"textDocumentSync":       map[string]any{"openClose": true, "change": 1, "save": true}, // 1: the whole text
			"hoverProvider":          true,
			"completionProvider":     map[string]any{"triggerCharacters": []string{".", "\"", "/", ":"}},
			"signatureHelpProvider":  map[string]any{"triggerCharacters": []string{"(", ","}},
			"definitionProvider":     true,
			"referencesProvider":     true,
			"documentSymbolProvider": true,
			"semanticTokensProvider": map[string]any{"full": true, "legend": map[string]any{"tokenTypes": tokenTypes, "tokenModifiers": tokenModifiers}},
		},
	}
}

// place is where a request points to.
func (d *document) place(p position) lang.Place {
	line, col := split(d.text).place(p)
	return lang.Place{Label: d.label, Line: line, Col: col}
}

// markdown is a text for the editor.
func markdown(text string) *markup { return &markup{markupMarkdown, text} }

// hover describes what is under the cursor. A text that does not parse has
// nothing to say: the diagnostics tell why.
func (s *server) hover(_ context.Context, d *document, p referenceParams) (any, error) {
	at := d.place(p.Position)
	e := d.project.editor
	sym, from, to, err := e.At(at)
	if err != nil || sym == nil {
		return nil, nil
	}
	runs := ""
	if sym.Func != nil && sym.Def.Label != "" {
		if by, err := lang.FunctionUses(sym.Def.Label, d.project.read, e.Reg); err == nil {
			if uses, ok := by[sym.Func.Name]; ok {
				runs = lang.Summary(uses, true)
			}
		}
	}
	source := "" // of a constant: its value says more than its name
	if sym.Kind == lang.SymbolConstant && sym.Def.Label != "" {
		if src, err := d.project.read(sym.Def.Label); err == nil {
			source = strings.TrimSpace(split(normal(string(src))).at(sym.Def.Line))
		}
	}
	return hover{Contents: *markdown(describe(sym, runs, source)), Range: split(d.text).span(at.Line, from, to)}, nil
}

// itemKinds are the kinds of the proposals.
var itemKinds = map[string]int{
	lang.SymbolFunction: itemFunction, lang.SymbolOperation: itemFunction, lang.SymbolNamespace: itemModule,
	lang.SymbolModule: itemModule, lang.SymbolConstant: itemConstant, lang.SymbolParameter: itemVariable,
	lang.SymbolArgument: itemProperty, lang.SymbolField: itemField, lang.SymbolVariable: itemVariable,
	lang.SymbolValue: itemValue,
}

// completion proposes what may be written at the cursor.
func (s *server) completion(_ context.Context, d *document, p referenceParams) (any, error) {
	at := d.place(p.Position)
	offset := lang.Offset(d.text, at.Line, at.Col)
	found, prefix := d.project.editor.Complete(d.label, d.text, offset, d.project.labels)
	out := completionList{Items: []completionItem{}}
	if !strings.HasSuffix(d.text[:offset], prefix) { // written with escapes
		return out, nil
	}
	over := split(d.text).span(at.Line, at.Col-len([]rune(prefix)), at.Col)
	for i, sym := range found {
		if len(prefix) > 0 && !strings.HasPrefix(strings.ToLower(sym.Name), strings.ToLower(prefix)) {
			continue
		}
		if len(out.Items) == maxItems {
			out.IsIncomplete = true
			break
		}
		item := completionItem{
			Label: sym.Name, Kind: itemKinds[sym.Kind], Detail: clean(sym.Type()),
			SortText: "1" + sym.Name, TextEdit: &textEdit{Range: over, NewText: sym.Name},
		}
		switch {
		case sym.Kind == lang.SymbolArgument: // first, in their order
			item.SortText = fmt.Sprintf("0%04d", i)
			item.TextEdit.NewText += "="
		case strings.HasPrefix(sym.Name, "_"):
			item.SortText = "2" + sym.Name
		}
		if sym.Kind != lang.SymbolModule && sym.Kind != lang.SymbolValue {
			item.Documentation = markdown(describe(sym, "", ""))
		}
		out.Items = append(out.Items, item)
	}
	return out, nil
}

// signatureHelp describes the call that is being written.
func (s *server) signatureHelp(_ context.Context, d *document, p referenceParams) (any, error) {
	at := d.place(p.Position)
	c := d.project.editor.CallAt(d.label, d.text, lang.Offset(d.text, at.Line, at.Col))
	if c == nil {
		return nil, nil
	}
	label, where := signature(c.Name, c.Args)
	info := signatureInformation{Label: label, Parameters: []parameterInformation{}}
	summary := ""
	switch {
	case c.Func.Func != nil:
		summary = c.Func.Func.Summary
	case c.Func.Op != nil:
		doc, _ := lang.ReadOperationDoc(c.Name, c.Func.Op.Desc.GetDoc())
		summary = doc.Summary
	}
	if summary != "" {
		info.Documentation = markdown(prose(summary))
	}
	for i, a := range c.Args {
		one := parameterInformation{Label: where[i]}
		if a.Value != nil && a.Value.Doc != "" {
			one.Documentation = markdown(prose(a.Value.Doc))
		}
		info.Parameters = append(info.Parameters, one)
	}
	active := c.Active
	if active < 0 { // beyond the last one: none is
		active = len(c.Args)
	}
	return signatureHelp{Signatures: []signatureInformation{info}, ActiveParameter: active}, nil
}

// locations turns places of modules into those of files. A module that is not
// on disk is left out.
func (s *server) locations(p *project, spans []lang.Span) []location {
	out := []location{}
	texts := map[string]lines{}
	for _, at := range spans {
		file := p.file(at.Label)
		if file == "" {
			continue
		}
		text, ok := texts[at.Label]
		if !ok {
			src, err := p.read(at.Label)
			if err != nil {
				continue
			}
			text = split(normal(string(src)))
			texts[at.Label] = text
		}
		out = append(out, location{URI: s.uri(file), Range: text.span(at.Line, at.Col, at.Col+at.Len)})
	}
	return out
}

// uri is the address of a file, as the editor writes it if it has it open.
func (s *server) uri(file string) string {
	for _, d := range s.docs {
		if d.file == file {
			return d.uri
		}
	}
	return uriOf(file)
}

// definition is where what is under the cursor is defined.
func (s *server) definition(_ context.Context, d *document, p referenceParams) (any, error) {
	sym, _, _, err := d.project.editor.At(d.place(p.Position))
	if err != nil || sym == nil || sym.Def.Label == "" {
		return nil, nil
	}
	size := len([]rune(sym.Name))
	if sym.Kind == lang.SymbolModule {
		size = 0
	}
	return s.locations(d.project, []lang.Span{{Place: sym.Def, Len: size}}), nil
}

// references lists where the project names what is under the cursor.
func (s *server) references(ctx context.Context, d *document, p referenceParams) (any, error) {
	e, at := d.project.editor, d.place(p.Position)
	found, err := e.References(ctx, at, d.project.modules())
	if err != nil {
		return nil, nil // the text does not parse; handle tells the end of ctx
	}
	if !p.Context.IncludeDeclaration && len(found) > 0 {
		def := found[0].Symbol.Def
		found = slices.DeleteFunc(found, func(f lang.Span) bool { return f.Place == def })
	}
	return s.locations(d.project, found), nil
}

// symbols lists the functions and the values of a text.
func (s *server) symbols(_ context.Context, d *document, _ referenceParams) (any, error) {
	found, err := d.project.editor.Outline(d.label)
	if err != nil {
		return nil, nil
	}
	text := split(d.text)
	out := []documentSymbol{}
	for _, sym := range found {
		if sym.Def.Label != d.label {
			continue
		}
		one := documentSymbol{Name: sym.Name, Detail: clean(sym.Type()), Kind: symbolConstant}
		one.SelectionRange = text.span(sym.Def.Line, sym.Def.Col, sym.Def.Col+len([]rune(sym.Name)))
		one.Range = one.SelectionRange
		if sym.Func != nil {
			one.Kind = symbolFunction
			one.Range.Start.Character = 0
		}
		if sym.End > sym.Def.Line {
			one.Range.End = text.position(sym.End, len(text.at(sym.End))+1)
		}
		out = append(out, one)
	}
	return out, nil
}

// tokens tells the editor how to colour the names of a text.
func (s *server) tokens(_ context.Context, d *document, _ referenceParams) (any, error) {
	names, err := d.project.editor.Names(d.label)
	if err != nil {
		return nil, nil // it keeps the colours it has
	}
	text := split(d.text)
	data := []int{}
	var last position
	for _, n := range names {
		kind, bits := token(n.Symbol)
		at := text.span(n.Line, n.Col, n.Col+n.Len)
		from := at.Start.Character
		if at.Start.Line == last.Line {
			from -= last.Character
		}
		data = append(data, at.Start.Line-last.Line, from, at.End.Character-at.Start.Character, kind, bits)
		last = at.Start
	}
	return map[string]any{"data": data}, nil
}

// token is the type and the modifiers of a name, by the legend.
func token(s *lang.Symbol) (kind, bits int) {
	add := func(modifier string) {
		if i := slices.Index(tokenModifiers, modifier); i >= 0 {
			bits |= 1 << i
		}
	}
	name := "variable"
	switch s.Kind {
	case lang.SymbolFunction, lang.SymbolOperation:
		name = "function"
	case lang.SymbolNamespace, lang.SymbolModule:
		name = "namespace"
	case lang.SymbolParameter, lang.SymbolArgument:
		name = "parameter"
	case lang.SymbolField:
		name = "property"
	case lang.SymbolConstant:
		add("readonly")
	}
	if s.Builtin && s.Kind != lang.SymbolArgument && s.Kind != lang.SymbolField {
		add("defaultLibrary")
	}
	if s.Op != nil && s.Kind == lang.SymbolOperation {
		add(s.Op.Effect())
	}
	switch of, _, _ := strings.Cut(s.Type(), "["); {
	case strings.Contains(s.Type(), "secret"):
		add("secret")
	case of == "future":
		add("future")
	case strings.Contains(s.Type(), "host"):
		add("host")
	}
	return slices.Index(tokenTypes, name), bits
}

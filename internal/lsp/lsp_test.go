package lsp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dihedron/sidera/internal/module"
	"github.com/dihedron/sidera/internal/plugin"
)

// unpack writes a directory of testdata to dir.
func unpack(t testing.TB, from, dir string) {
	t.Helper()
	sub, err := fs.Sub(testdata, "testdata/"+from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(dir, sub); err != nil {
		t.Fatal(err)
	}
}

// project makes the project of the tests, with its module from Git vendored
// and pinned, and gives its root.
func projectDir(t testing.TB) string {
	t.Helper()
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	unpack(t, "project", root)
	pin := plugin.ModulePin{Repo: "example.org/acme/web", Ref: "v1", Commit: strings.Repeat("a", 40)}
	dir := filepath.Join(root, filepath.FromSlash(module.Rel(module.VendorDir, pin)))
	unpack(t, "git", dir)
	if pin.SHA256, err = module.Hash(dir); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(plugin.Lock{Version: 1, Plugins: []plugin.Pin{}, Modules: []plugin.ModulePin{pin}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, plugin.Lockfile), b, 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

// client is an editor that talks to a server.
type client struct {
	t    testing.TB
	in   io.WriteCloser
	out  *bufio.Reader
	id   int
	seen []message // the notifications, and not the answers
	done chan error
}

// start starts a server and says nothing yet.
func start(t testing.TB) *client {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	c := &client{t: t, in: inW, out: bufio.NewReaderSize(outR, maxHeaders), done: make(chan error, 1)}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	over := make(chan struct{})
	go func() {
		defer close(over)
		err := Serve(ctx, inR, outW, Options{Version: "1.2.3", Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
		_ = outW.CloseWithError(io.EOF)
		c.done <- err
	}()
	t.Cleanup(func() {
		cancel()
		_ = inW.Close()
		_ = outR.Close()
		<-over // it has the project's directory open, which Windows then does not remove
	})
	return c
}

// send sends a message.
func (c *client) send(v any) {
	c.t.Helper()
	if err := write(c.in, v); err != nil {
		c.t.Fatal(err)
	}
}

// say sends a notification.
func (c *client) say(method string, params any) {
	c.t.Helper()
	c.send(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

// next reads a message of the server.
func (c *client) next() (m message, a answer) {
	c.t.Helper()
	b, err := readBody(c.out)
	if err != nil {
		c.t.Fatal(err)
	}
	if err := errors.Join(json.Unmarshal(b, &m), json.Unmarshal(b, &a)); err != nil {
		c.t.Fatalf("%v: %s", err, b)
	}
	return m, a
}

// ask sends a request and reads its result into to; it gives the error.
func (c *client) ask(method string, params, to any) *rpcError {
	c.t.Helper()
	c.id++
	c.send(map[string]any{"jsonrpc": "2.0", "id": c.id, "method": method, "params": params})
	for {
		m, a := c.next()
		if m.Method != "" {
			c.seen = append(c.seen, m)
			continue
		}
		if string(a.ID) != fmt.Sprint(c.id) {
			c.t.Fatalf("the answer to %s, want %d", a.ID, c.id)
		}
		if a.Error == nil && to != nil {
			if err := json.Unmarshal(a.Result, to); err != nil {
				c.t.Fatalf("%s: %v: %s", method, err, a.Result)
			}
		}
		return a.Error
	}
}

// diagnostics waits for those of a text.
func (c *client) diagnostics(uri string) []diagnostic {
	c.t.Helper()
	for {
		var m message
		if len(c.seen) > 0 {
			m, c.seen = c.seen[0], c.seen[1:]
		} else {
			m, _ = c.next()
		}
		var p diagnosticsParams
		if m.Method == "textDocument/publishDiagnostics" && json.Unmarshal(m.Params, &p) == nil && p.URI == uri {
			return p.Diagnostics
		}
	}
}

// opened starts a server on a new project, with files open, and gives the
// addresses of the files after it.
func opened(t testing.TB, files ...string) (c *client, uri func(string) string) {
	t.Helper()
	root := projectDir(t)
	uri = func(f string) string { return uriOf(filepath.Join(root, filepath.FromSlash(f))) }
	c = start(t)
	if err := c.ask("initialize", map[string]any{"rootUri": uriOf(root)}, nil); err != nil {
		t.Fatal(err)
	}
	c.say("initialized", map[string]any{})
	for _, f := range files {
		c.open(uri(f), testFile("project/"+f))
	}
	return c, uri
}

func (c *client) open(uri, text string) {
	c.t.Helper()
	c.say("textDocument/didOpen", map[string]any{"textDocument": map[string]any{"uri": uri, "version": 1, "text": text}})
}

func (c *client) change(uri, text string) {
	c.t.Helper()
	c.say("textDocument/didChange", map[string]any{"textDocument": map[string]any{"uri": uri, "version": 2}, "contentChanges": []any{map[string]any{"text": text}}})
}

// where are the parameters for the n-th occurrence of a word in a text, moved
// by some characters of ASCII.
func where(t testing.TB, uri, text, word string, n, move int) map[string]any {
	t.Helper()
	at := -1
	for ; n > 0; n-- {
		i := strings.Index(text[at+1:], word)
		if i < 0 {
			t.Fatalf("no %q", word)
		}
		at += 1 + i
	}
	line := strings.Count(text[:at], "\n")
	return map[string]any{
		"textDocument": map[string]any{"uri": uri},
		"position":     position{line, units(text[strings.LastIndex(text[:at], "\n")+1:at]) + move},
	}
}

func TestSession(t *testing.T) {
	c := start(t)
	if err := c.ask("textDocument/hover", map[string]any{}, nil); err == nil || err.Code != codeNotInitialized {
		t.Errorf("before initialize: %v", err)
	}
	c.open("file:///x.star", "x = 1") // too early: left alone
	var info struct {
		ServerInfo   struct{ Name, Version string }
		Capabilities map[string]any
	}
	if err := c.ask("initialize", map[string]any{"rootUri": nil}, &info); err != nil {
		t.Fatal(err)
	}
	if info.ServerInfo.Name != "sidera" || info.ServerInfo.Version != "1.2.3" || info.Capabilities["hoverProvider"] != true {
		t.Errorf("initialize: %+v", info)
	}
	for method, code := range map[string]int{"initialize": codeInvalidRequest, "no/such": codeNotFound} {
		if err := c.ask(method, map[string]any{}, nil); err == nil || err.Code != code {
			t.Errorf("%s: %v", method, err)
		}
	}
	if err := c.ask("textDocument/hover", []int{1}, nil); err == nil || err.Code != codeInvalidParams {
		t.Errorf("wrong parameters: %v", err)
	}
	if err := c.ask("textDocument/hover", map[string]any{"textDocument": map[string]any{"uri": "file:///x.star"}}, nil); err == nil || err.Code != codeInvalidParams {
		t.Errorf("a text that is not open: %v", err)
	}
	// notifications that make no sense, or that nobody knows, are left alone
	for _, m := range []string{"textDocument/didOpen", "textDocument/didChange", "textDocument/didClose", "$/setTrace"} {
		c.say(m, []int{1})
	}
	c.change("file:///x.star", "y")
	c.say("textDocument/didClose", map[string]any{"textDocument": map[string]any{"uri": "file:///x.star"}})
	c.send([]int{1}) // no message
	if _, a := c.next(); a.Error == nil || a.Error.Code != codeInvalidRequest {
		t.Errorf("no message: %+v", a)
	}
	c.send(map[string]any{"jsonrpc": "2.0", "id": 7, "result": nil}) // an answer that nobody waits for
	if err := c.ask("shutdown", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.ask("textDocument/hover", map[string]any{}, nil); err == nil || err.Code != codeInvalidRequest {
		t.Errorf("after shutdown: %v", err)
	}
	c.say("exit", nil)
	if err := <-c.done; err != nil {
		t.Error(err)
	}
}

func TestEnds(t *testing.T) {
	c := start(t)
	c.say("exit", nil)
	if err := <-c.done; err == nil || !strings.Contains(err.Error(), "exit without shutdown") {
		t.Error(err)
	}
	c = start(t)
	_ = c.in.Close()
	if err := <-c.done; !errors.Is(err, io.EOF) {
		t.Error(err)
	}
	c = start(t)
	if _, err := io.WriteString(c.in, "Content-Length: x\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	if err := <-c.done; err == nil || !strings.Contains(err.Error(), `Content-Length "x"`) {
		t.Error(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := Serve(ctx, strings.NewReader(""), io.Discard, Options{Log: slog.Default()}); err == nil {
		t.Error("a context that ended")
	}
}

func TestHover(t *testing.T) {
	c, uri := opened(t, "main.star")
	main, text := uri("main.star"), testFile("project/main.star")
	var h hover
	for _, x := range []struct {
		word string
		n    int
		want []string
	}{
		{"deploy(", 1, []string{"def deploy(h, site, port = PORT, key = None)", "Puts a site on a host.", `\<script\>`, `\[here\](command:x)`, "**h** (host): where to put it.", "**Returns** bool: whether", "**Fails** When there is no such site.", "**Example**", "**Operations** ensures on hosts (file.content)"}},
		{"query", 1, []string{"cmd.query", "reads on hosts", "**script**", "**Output**"}},
		{"@op//cmd", 1, []string{"cmd", "**Operations**", "- **query** (only reads on hosts; ", ": Runs a shell script that only looks.", "- **sh** (acts on hosts): Runs a shell script."}},
		{"PORT", 1, []string{"PORT = 443", "The port of https."}},
		{"publish(", 1, []string{"Tells the world."}},
		{"//lib/site", 1, []string{"Serves sites."}},
		{"site, port", 1, []string{"site: string", `"shop"`, "the site"}},
	} {
		h = hover{}
		if err := c.ask("textDocument/hover", where(t, main, text, x.word, x.n, 0), &h); err != nil {
			t.Fatal(err)
		}
		for _, w := range x.want {
			if !strings.Contains(h.Contents.Value, w) {
				t.Errorf("%s: no %q in\n%s", x.word, w, h.Contents.Value)
			}
		}
		if strings.Contains(h.Contents.Value, "<script>") {
			t.Errorf("%s: HTML in the text", x.word)
		}
	}
	// after a character of two UTF-16 units: note = "𝒞é"; deploy
	_ = c.ask("textDocument/hover", where(t, main, text, "deploy(", 1, 0), &h)
	if h.Range != (span{position{14, 22}, position{14, 28}}) {
		t.Errorf("range %+v", h.Range)
	}
	var none *hover
	if err := c.ask("textDocument/hover", where(t, main, text, "for h", 1, 0), &none); err != nil || none != nil {
		t.Errorf("a keyword: %v %v", none, err)
	}
	c.change(main, "def (")
	if err := c.ask("textDocument/hover", where(t, main, "def (", "def", 1, 0), &none); err != nil || none != nil {
		t.Errorf("a text that does not parse: %v %v", none, err)
	}
}

func TestCompletion(t *testing.T) {
	c, uri := opened(t, "main.star")
	main, text := uri("main.star"), testFile("project/main.star")
	complete := func(written string) (labels []string, items []completionItem) {
		t.Helper()
		now := text + "    " + written
		c.change(main, now)
		var l completionList
		p := where(t, main, now, written, strings.Count(now, written), len(written))
		if err := c.ask("textDocument/completion", p, &l); err != nil {
			t.Fatal(err)
		}
		for _, i := range l.Items {
			labels = append(labels, i.Label)
		}
		return labels, l.Items
	}
	has := func(written string, want ...string) []completionItem {
		t.Helper()
		labels, items := complete(written)
		for _, w := range want {
			if !slices.Contains(labels, w) {
				t.Errorf("%s: no %s in %v", written, w, labels)
			}
		}
		return items
	}
	has("cmd.", "query", "run", "ensure")
	has("dep", "deploy")
	items := has("deploy(hosts, po", "port")
	if e := items[0].TextEdit; items[0].Label != "port" || e.NewText != "port=" || e.Range.End.Character-e.Range.Start.Character != 2 {
		t.Errorf("an argument: %+v %+v", items[0], e)
	}
	if !strings.HasPrefix(items[0].SortText, "0") || items[0].Documentation == nil || items[0].Kind != itemProperty {
		t.Errorf("an argument: %+v", items[0])
	}
	if labels, _ := complete("deploy(hosts, zzz"); len(labels) != 0 {
		t.Errorf("nothing begins so: %v", labels)
	}
	if labels, _ := complete(`log.info("a\tb`); len(labels) != 0 {
		t.Errorf("a text: %v", labels)
	}
	// in a load
	for written, want := range map[string][]string{
		`load("`:                            {"//lib/site.star", "@op//cmd", "@git//example.org/acme/web:web.star@v1"},
		`load("//lib/site.star", "`:         {"PORT", "deploy"},
		`load("@op//file", "`:               {"file"},
		`load("@git//example.org/acme/web:`: {"@git//example.org/acme/web:helper.star@v1"},
	} {
		now := written
		c.change(main, now)
		var l completionList
		if err := c.ask("textDocument/completion", where(t, main, now, now, 1, len(now)), &l); err != nil {
			t.Fatal(err)
		}
		var labels []string
		for _, i := range l.Items {
			labels = append(labels, i.Label)
		}
		for _, w := range want {
			if !slices.Contains(labels, w) {
				t.Errorf("%s: no %s in %v", written, w, labels)
			}
		}
		if slices.Contains(labels, "//fleet.star") {
			t.Errorf("%s: a fleet file", written)
		}
	}
}

func TestSignatureHelp(t *testing.T) {
	c, uri := opened(t, "main.star")
	main, text := uri("main.star"), testFile("project/main.star")
	help := func(written string) *signatureHelp {
		t.Helper()
		now := text + "    " + written
		c.change(main, now)
		var h *signatureHelp
		if err := c.ask("textDocument/signatureHelp", where(t, main, now, written, 1, len(written)), &h); err != nil {
			t.Fatal(err)
		}
		return h
	}
	h := help(`deploy(hosts, "x", port = `)
	if h == nil {
		t.Fatal("nothing")
	}
	s := h.Signatures[0]
	if s.Label != "deploy(h: host, site: string, port: int = PORT, key: optional[secret] = None)" || h.ActiveParameter != 2 || s.Documentation.Value != "Puts a site on a host." {
		t.Errorf("%+v", h)
	}
	if at := s.Parameters[2]; s.Label[at.Label[0]:at.Label[1]] != "port: int = PORT" || at.Documentation.Value != "where it listens." {
		t.Errorf("%+v", at)
	}
	if h := help("cmd.query(h, script = "); h == nil || !strings.HasPrefix(h.Signatures[0].Label, "cmd.query(") || h.Signatures[0].Documentation == nil {
		t.Errorf("an operation: %+v", h)
	}
	if h := help("cmd.query(h, nothing = "); h == nil || h.ActiveParameter != len(h.Signatures[0].Parameters) {
		t.Errorf("an argument that there is not: %+v", h)
	}
	if h := help("x = 1"); h != nil {
		t.Errorf("no call: %+v", h)
	}
}

func TestDefinitionAndReferences(t *testing.T) {
	c, uri := opened(t, "main.star")
	main, text := uri("main.star"), testFile("project/main.star")
	git := "vendor/modules/example.org/acme/web@" + strings.Repeat("a", 40) + "/"
	define := func(uri, text, word string, n int) string {
		t.Helper()
		var l []location
		if err := c.ask("textDocument/definition", where(t, uri, text, word, n, 0), &l); err != nil {
			t.Fatal(err)
		}
		if len(l) == 0 {
			return ""
		}
		return fmt.Sprintf("%s:%d:%d", l[0].URI, l[0].Range.Start.Line, l[0].Range.Start.Character)
	}
	for _, x := range []struct {
		word string
		n    int
		want string
	}{
		{"deploy(", 1, uri("lib/site.star") + ":7:4"},
		{"PORT)", 1, uri("lib/site.star") + ":5:0"},
		{"//lib/site", 1, uri("lib/site.star") + ":0:0"},
		{"publish(", 1, uri(git+"web.star") + ":4:4"},
		{"hosts:", 1, main + ":12:4"},
		{"query", 1, ""},
	} {
		if got := define(main, text, x.word, x.n); got != x.want {
			t.Errorf("%s: %s, want %s", x.word, got, x.want)
		}
	}
	// a file of the module from Git loads from its own repository
	web := testFile("git/web.star")
	c.open(uri(git+"web.star"), web)
	if got := define(uri(git+"web.star"), web, "helper(", 1); got != uri(git+"helper.star")+":2:4" {
		t.Errorf("helper: %s", got)
	}
	refs := func(decl bool) (out []string) {
		p := where(t, main, text, "PORT", 1, 0)
		p["context"] = map[string]any{"includeDeclaration": decl}
		var l []location
		if err := c.ask("textDocument/references", p, &l); err != nil {
			t.Fatal(err)
		}
		for _, x := range l {
			out = append(out, fmt.Sprintf("%s:%d", strings.TrimPrefix(x.URI, uri("")+"/"), x.Range.Start.Line))
		}
		return out
	}
	want := []string{"lib/site.star:5", "lib/site.star:7", "main.star:4", "main.star:14"}
	if got := refs(true); !slices.Equal(got, want) {
		t.Errorf("references %v, want %v", got, want)
	}
	if got := refs(false); !slices.Equal(got, want[1:]) {
		t.Errorf("references %v, want %v", got, want[1:])
	}
}

func TestSymbolsAndTokens(t *testing.T) {
	c, uri := opened(t, "main.star", "lib/site.star")
	at := func(f string) map[string]any {
		return map[string]any{"textDocument": map[string]any{"uri": uri(f)}}
	}
	var symbols []documentSymbol
	if err := c.ask("textDocument/documentSymbol", at("lib/site.star"), &symbols); err != nil {
		t.Fatal(err)
	}
	if len(symbols) != 2 || symbols[0].Name != "PORT" || symbols[1].Name != "deploy" || symbols[1].Kind != symbolFunction || symbols[1].Range.Start != (position{7, 0}) || symbols[1].Range.End.Line != 27 {
		t.Errorf("%+v", symbols)
	}
	var tokens struct{ Data []int }
	if err := c.ask("textDocument/semanticTokens/full", at("main.star"), &tokens); err != nil {
		t.Fatal(err)
	}
	text := split(testFile("project/main.star"))
	found := map[string][]string{}
	line, char := 0, 0
	for d := tokens.Data; len(d) > 0; d = d[5:] {
		if d[0] > 0 {
			line, char = line+d[0], 0
		}
		char += d[1]
		l, col := text.place(position{line, char})
		_, end := text.place(position{line, char + d[2]})
		is := []string{tokenTypes[d[3]]}
		for i, m := range tokenModifiers {
			if d[4]&(1<<i) != 0 {
				is = append(is, m)
			}
		}
		found[string([]rune(text.at(l))[col-1:end-1])] = is
	}
	for name, want := range map[string]string{
		"query": "function reads", "deploy": "function", "PORT": "variable readonly", "cmd": "namespace",
		"params": "", "select": "", "h": "variable host", "port": "parameter",
	} {
		if got := strings.Join(found[name], " "); got != want && (want != "" || got == "") {
			t.Errorf("%s is %q, want %q", name, got, want)
		}
	}
	c.change(uri("main.star"), "def (")
	for _, m := range []string{"documentSymbol", "semanticTokens/full"} {
		var none any
		if err := c.ask("textDocument/"+m, at("main.star"), &none); err != nil || none != nil {
			t.Errorf("%s of a text that does not parse: %v %v", m, none, err)
		}
	}
}

func TestDiagnostics(t *testing.T) {
	c, uri := opened(t, "main.star", "fleet.star")
	for _, f := range []string{"fleet.star", "main.star"} { // in the order they come
		if d := c.diagnostics(uri(f)); len(d) != 0 {
			t.Errorf("%s: %+v", f, d)
		}
	}
	text := testFile("project/main.star")
	c.change(uri("main.star"), strings.Replace(text, "script =", "scrip =", 1))
	if d := c.diagnostics(uri("main.star")); len(d) == 0 || d[0].Range.Start.Line != 15 || d[0].Severity != severityError || !strings.Contains(d[0].Message, "scrip") {
		t.Errorf("a wrong argument: %+v", d)
	}
	// line ends of Windows and of old Macs count as the protocol says
	for _, end := range []string{"\r\n", "\r"} {
		c.change(uri("main.star"), "x = 1"+end+"y = 𝒞"+end)
		if d := c.diagnostics(uri("main.star")); len(d) == 0 || d[0].Range.Start != (position{1, 4}) {
			t.Errorf("%q: %+v", end, d)
		}
	}
	// a change in the module that it loads
	c.change(uri("main.star"), text)
	_ = c.diagnostics(uri("main.star"))
	c.open(uri("lib/site.star"), "PORT = 1\n")
	if d := c.diagnostics(uri("main.star")); len(d) == 0 || !strings.Contains(d[0].Message, "deploy") {
		t.Errorf("a name that is gone: %+v", d)
	}
	c.say("textDocument/didClose", map[string]any{"textDocument": map[string]any{"uri": uri("lib/site.star")}})
	if d := c.diagnostics(uri("main.star")); len(d) != 0 {
		t.Errorf("closed, so that of the disk counts: %+v", d)
	}
	c.change(uri("main.star"), "# "+strings.Repeat("x", 5<<20))
	if d := c.diagnostics(uri("main.star")); len(d) != 1 || !strings.Contains(d[0].Message, "larger than") {
		t.Errorf("a large text: %+v", d)
	}
}

// TestLockfile checks that the server follows sidera.lock, and fetches nothing.
func TestLockfile(t *testing.T) {
	c, uri := opened(t, "main.star")
	if d := c.diagnostics(uri("main.star")); len(d) != 0 {
		t.Fatalf("%+v", d)
	}
	lock := fileOf(uri(plugin.Lockfile))
	if err := os.WriteFile(lock, []byte(`{"version": 1, "plugins": []}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c.say("textDocument/didSave", nil)
	if d := c.diagnostics(uri("main.star")); len(d) != 1 || !strings.Contains(d[0].Message, "sidera module lock") {
		t.Errorf("not pinned: %+v", d)
	}
	shown := func(want string) {
		t.Helper()
		c.say("textDocument/didSave", nil)
		for {
			m, _ := c.next()
			if m.Method == "window/showMessage" {
				if !strings.Contains(string(m.Params), want) {
					t.Errorf("%s: no %q", m.Params, want)
				}
				return
			}
		}
	}
	// a plugin that is not installed: its operations are unknown, the rest works
	if err := os.WriteFile(lock, []byte(`{"version": 1, "plugins": [{"name": "nope", "version": "1.0.0", "sha256": {"linux/amd64": "`+strings.Repeat("a", 64)+`"}}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	shown("nope")
	var h *hover
	if err := c.ask("textDocument/hover", where(t, uri("main.star"), testFile("project/main.star"), "query", 1, 0), &h); err != nil || h == nil {
		t.Errorf("no plugin: %v %v", h, err)
	}
	// one that cannot be read: nothing works, and the server goes on
	if err := os.WriteFile(lock, []byte(`{`), 0o600); err != nil {
		t.Fatal(err)
	}
	shown(plugin.Lockfile)
	if err := c.ask("textDocument/hover", where(t, uri("main.star"), testFile("project/main.star"), "query", 1, 0), &h); err != nil || h != nil {
		t.Errorf("no project: %v %v", h, err)
	}
}

func TestCancel(t *testing.T) {
	inR, inW := io.Pipe()
	s := &server{Options: Options{Log: slog.Default()}, out: io.Discard, pending: map[string]context.CancelFunc{}}
	jobs := make(chan job, 2)
	go s.read(t.Context(), inR, jobs)
	if err := write(inW, message{Version: "2.0", ID: json.RawMessage("1"), Method: "textDocument/hover"}); err != nil {
		t.Fatal(err)
	}
	j := <-jobs
	if err := write(inW, map[string]any{"method": "$/cancelRequest", "params": map[string]any{"id": 1}}); err != nil {
		t.Fatal(err)
	}
	<-j.ctx.Done()
	var out bytes.Buffer
	s.out = &out
	if _, err := s.handle(t.Context(), j); err != nil || !strings.Contains(out.String(), fmt.Sprint(codeCancelled)) {
		t.Errorf("%v: %s", err, &out)
	}
	if len(s.pending) != 0 {
		t.Error("the request is still there")
	}
}

func TestPlaces(t *testing.T) {
	l := split("a𝒞é b\nx")
	for col, char := range []int{0, 1, 3, 4, 5, 6} {
		if p := l.position(1, col+1); p != (position{0, char}) {
			t.Errorf("column %d: %+v", col+1, p)
		}
		if line, c := l.place(position{0, char}); line != 1 || c != col+1 {
			t.Errorf("character %d: %d", char, c)
		}
	}
	if _, c := l.place(position{0, 2}); c != 2 {
		t.Errorf("the middle of a character: %d", c)
	}
	for _, p := range []position{{0, 99}, {9, 9}, {-1, -1}} {
		line, col := l.place(p)
		_ = l.position(line, col)
		_ = l.word(line, col)
	}
	for uri, want := range map[string]string{
		"file:///a/b%20c.star": "/a/b c.star", "untitled:x": "", "http://x/y": "", "file://host/x": "", "%": "", "file:///c%3A/x": "c:/x",
	} {
		if got := filepath.ToSlash(fileOf(uri)); got != want {
			t.Errorf("%s: %q, want %q", uri, got, want)
		}
	}
	if got := uriOf("/a/b c.star"); got != "file:///a/b%20c.star" {
		t.Error(got)
	}
}

func TestRootOf(t *testing.T) {
	root := projectDir(t)
	if got := rootOf(filepath.Join(root, "lib", "site.star"), nil); got != root {
		t.Error(got)
	}
	in := filepath.Join(root, "vendor", "modules", "x", "y@z")
	if err := os.MkdirAll(in, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(in, plugin.Lockfile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := rootOf(filepath.Join(in, "a.star"), nil); got != root {
		t.Errorf("a module with a lockfile: %s", got)
	}
	free := t.TempDir()
	file := filepath.Join(free, "a", "b", "c.star")
	if got := rootOf(file, nil); got != filepath.Dir(file) {
		t.Error(got)
	}
	if got := rootOf(file, []string{free, filepath.Join(free, "a"), root}); got != filepath.Join(free, "a") {
		t.Errorf("the folder of the editor: %s", got)
	}
}

func TestMarkdown(t *testing.T) {
	if got := prose("a\x1b[1m <b> [x](command:y) https://z \u202e"); strings.ContainsAny(got, "\x1b\u202e") || strings.Contains(got, "https://") || !strings.Contains(got, `\<b\>`) {
		t.Errorf("%q", got)
	}
	if got := code("x\n````\ny"); !strings.HasPrefix(got, "`````python\n") || !strings.HasSuffix(got, "\n`````") {
		t.Errorf("%q", got)
	}
}

// FuzzMessages gives the server whatever an input may have, after a good
// beginning: it must answer or end, and not fail by itself.
func FuzzMessages(f *testing.F) {
	root := projectDir(f)
	uri := uriOf(filepath.Join(root, "main.star"))
	body := func(method string, params any) string {
		b, err := json.Marshal(params)
		if err != nil {
			f.Fatal(err)
		}
		return fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":%q,"params":%s}`, method, b)
	}
	text := testFile("project/main.star")
	for _, m := range []string{"hover", "completion", "signatureHelp", "definition", "references", "documentSymbol", "semanticTokens/full"} {
		f.Add(body("textDocument/"+m, where(f, uri, text, "deploy(", 1, 7)), text)
	}
	f.Add(body("textDocument/didOpen", map[string]any{"textDocument": map[string]any{"uri": uri, "text": "x"}}), "\r")
	f.Add("Content-Length: 99999999999\r\n\r\n", "")
	f.Add("{", "load(\"")
	f.Fuzz(func(t *testing.T, msg, text string) {
		var in bytes.Buffer
		for _, v := range []any{
			map[string]any{"id": 1, "method": "initialize", "params": map[string]any{}},
			map[string]any{"method": "textDocument/didOpen", "params": map[string]any{"textDocument": map[string]any{"uri": uri, "text": text}}},
		} {
			if err := write(&in, v); err != nil {
				t.Fatal(err)
			}
		}
		fmt.Fprintf(&in, "Content-Length: %d\r\n\r\n%s%s", len(msg), msg, msg)
		var log bytes.Buffer
		err := Serve(t.Context(), &in, io.Discard, Options{Log: slog.New(slog.NewTextHandler(&log, nil))})
		if err == nil {
			t.Error("it ended well without a shutdown")
		}
		if strings.Contains(log.String(), "panic=") {
			t.Error(log.String())
		}
	})
}

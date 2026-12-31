package web

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"

	"github.com/dihedron/sidera/internal/serve/store"
)

func TestExchangesOf(t *testing.T) {
	var events []store.Event
	for raw := range strings.Lines(testFile("requests.jsonl")) {
		if !strings.Contains(raw, "another task") {
			events = append(events, store.Event{Event: json.RawMessage(raw)})
		}
	}
	list, err := exchangesOf(events)
	if err != nil {
		t.Fatal(err)
	}
	got := ""
	for _, x := range list {
		got += fmt.Sprintf("# %s | %s | %s | %s | partly %v | again %d | %v\n%s\n--\n%s\n", x.Title, x.Result, x.Error, x.Took, x.Partly, x.Again, x.Headers, x.Request, x.Response)
	}
	if want := testFile("requests.txt"); got != want {
		t.Errorf("got\n%swant\n%s", got, want)
	}
	if _, err := exchangesOf([]store.Event{{Event: json.RawMessage(`{"type": "request", "attrs": 3}`)}}); err == nil {
		t.Error("no error for an event that is none")
	}
}

// A shell gets back the words that the line was made of, and runs nothing.
func TestCurlInAShell(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	nasty := "it's $(touch /nowhere/x) `id` \"q\" \\ !\n*"
	a := asked{}
	a.HTTP.Method, a.HTTP.URL = "PO ST", "http://h/?a="+nasty
	a.HTTP.Sent = [][2]string{{"X-A", nasty}, {"X-Auth-Token", "***"}, {"$(id)", "***"}}
	a.HTTP.Request = &body{Text: &nasty}
	line, _ := curl(a)
	out, err := exec.Command(sh, "-c", "curl() { printf '%s\\0' \"$@\"; }; X_AUTH_TOKEN=t; "+line).Output() //nolint:gosec // the point of the test
	want := []string{"-X", "PO ST", "http://h/?a=" + nasty, "-H", "X-A: " + nasty, "-H", "X-Auth-Token: t", "-H", "$(id): ***", "--data-raw", nasty, ""}
	if got := strings.Split(string(out), "\x00"); err != nil || !slices.Equal(got, want) {
		t.Errorf("%s\ngives %q, %v", line, got, err)
	}
}

func FuzzCurl(f *testing.F) {
	f.Add("http://h/", "X-A", "v", `{"a": 1}`)
	f.Add("'; id #", "$(id)", "***", "a\nb'\\")
	f.Fuzz(func(t *testing.T, url, name, value, text string) {
		if s := strings.Join([]string{url, name, value, text}, "|"); !utf8.ValidString(s) || strings.ContainsAny(s, "\x00\r") || value == "***" && headerName.MatchString(name) {
			return // no argument holds the first; the parser drops the second, which visible shows
		}
		a := asked{}
		a.HTTP.URL, a.HTTP.Sent, a.HTTP.Request = url, [][2]string{{name, value}}, &body{Text: &text}
		line, _ := curl(a)
		var words []*syntax.Word
		file, err := syntax.NewParser(syntax.Variant(syntax.LangPOSIX)).Parse(strings.NewReader(line), "")
		if err != nil || len(file.Stmts) != 1 {
			t.Fatalf("%q: %d commands, %v", line, len(file.Stmts), err)
		}
		if c, ok := file.Stmts[0].Cmd.(*syntax.CallExpr); ok {
			words = c.Args
		}
		got, err := expand.Fields(&expand.Config{}, words...)
		if want := []string{"curl", url, "-H", name + ": " + value, "--data-raw", text}; err != nil || !slices.Equal(got, want) {
			t.Errorf("%q gives %q, %v, want %q", line, got, err, want)
		}
	})
}

// What a plugin asked for is on the page of the run, from the events of its task
// only.
func TestRequestsPage(t *testing.T) {
	w := newSite(t)
	v := w.signIn("admin", w.first)
	v.furnish()
	voyage := v.find("/", `href="/voyages/(\d+)"`)
	v.want("simulate", 200, "simulate")(v.post("/voyages/"+voyage+"/runs", "mode", "simulate", "p.size", "large", "p.api_token", ""))
	run := v.find("/runs", `href="/runs/(\d+)"`)
	// the course of the site asks with http.get
	first := v.find("/runs/"+run+"/live", `data-load="(/runs/\d+/requests/[\d.]+)"`)
	v.want("http.get", 200, "curl http://127.0.0.1:")(v.get(first))
	n, at := w.eventsAfter(t, testFile("requests.jsonl"))
	path := func(part string) string { return fmt.Sprintf("/runs/%d/%s/%d.%d", n, part, at.Part, at.Seq+10) }
	live := v.live(run)
	if !strings.Contains(live, `data-load="`+path("requests")+`"`) || strings.Contains(live, path("commands")) {
		t.Errorf("live:\n%s", live)
	}
	for part, want := range map[string][]string{
		"requests":  {"curl -X POST https://nova.example.org/v2.1/servers", "&#34;X-Auth-Token: $X_AUTH_TOKEN&#34;", "Repeated 299 times", "grpcurl", "Incomplete", "uname -a", "a query"},
		"responses": {"202 Accepted", "X-Subject-Token: ***", "&#34;id&#34;: &#34;7&#34;", "its bodies are not recorded", "text/html, 60 bytes", "Linux web1", "it broke"},
	} {
		status, body := v.get(path(part))
		for _, text := range want {
			if status != 200 || !strings.Contains(body, text) {
				t.Errorf("%s: %d, no %q in\n%s", part, status, text, body)
			}
		}
		if strings.Contains(body, "<img") || strings.Contains(body, "of another task") {
			t.Errorf("%s: too much in\n%s", part, body)
		}
	}
	v.want("add bob", 200, "bob")(v.post("/users", "name", "bob", "password", "a first password"))
	if status, body := w.signIn("bob", "a first password").get(path("requests")); status == 200 || strings.Contains(body, "curl") {
		t.Errorf("bob, who may see nothing, sees %d:\n%s", status, body)
	}
}

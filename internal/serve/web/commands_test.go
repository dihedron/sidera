package web

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/dihedron/sidera/internal/durability/dbos/dbostest"
	"github.com/dihedron/sidera/internal/serve/store"
)

// Every line that has something behind it, in the order of the events: the
// numbers are those of the lines of commands.jsonl.
func TestShowCommands(t *testing.T) {
	tasks, got, n := map[string]*doing{}, "", 0
	for raw := range strings.Lines(testFile("commands.jsonl")) {
		n++
		h, ok, err := show([]byte(raw), tasks)
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			got += fmt.Sprintf("%d %s|%s|%v\n", n, h.What, h.Text, h.Commands)
		}
	}
	if want := testFile("commands.lines"); got != want {
		t.Errorf("got\n%swant\n%s", got, want)
	}
}

func TestCommandsOf(t *testing.T) {
	var events []store.Event
	for raw := range strings.Lines(testFile("commands.jsonl")) {
		if strings.Contains(raw, `"exec"`) && !strings.Contains(raw, "wait") || strings.Contains(raw, `"script_sha256"`) {
			events = append(events, store.Event{Event: json.RawMessage(raw)})
		}
	}
	list, err := commandsOf(events)
	if err != nil {
		t.Fatal(err)
	}
	got := ""
	for _, c := range list {
		got += fmt.Sprintf("%s | %s | %s | %q %v\n", c.Line, strings.Join(c.Facts, ", "), c.Error, c.Script, c.Open)
	}
	if want := testFile("commands.txt"); got != want {
		t.Errorf("got\n%swant\n%s", got, want)
	}
	if _, err := commandsOf([]store.Event{{Event: json.RawMessage(`{"attrs": 3}`)}}); err == nil {
		t.Error("no error for an event that is none")
	}
}

// eventsAfter adds events to the last part of the only run of the account, and
// returns the place before them.
func (w *site) eventsAfter(t *testing.T, lines string) (run int64, at store.Place) {
	t.Helper()
	db, err := pgx.Connect(t.Context(), dbostest.Shared(t).URL())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close(t.Context()) }()
	if err := db.QueryRow(t.Context(), `SELECT run, part, seq FROM sidera_serve.events WHERE account = $1 ORDER BY run DESC, part DESC, seq DESC LIMIT 1`, w.account).Scan(&run, &at.Part, &at.Seq); err != nil {
		t.Fatal(err)
	}
	seq := at.Seq
	for line := range strings.Lines(lines) {
		seq++
		if _, err := db.Exec(t.Context(), `INSERT INTO sidera_serve.events (account, run, part, seq, event) VALUES ($1, $2, $3, $4, $5)`, w.account, run, at.Part, seq, line); err != nil {
			t.Fatal(err)
		}
	}
	return run, at
}

// The page has what the operation ran, and nothing of another task or of the
// operation before; who may not see the run sees none of it.
func TestCommandsPage(t *testing.T) {
	w := newSite(t)
	v := w.signIn("admin", w.first)
	v.furnish()
	voyage := v.find("/", `href="/voyages/(\d+)"`)
	v.want("simulate", 200, "simulate")(v.post("/voyages/"+voyage+"/runs", "mode", "simulate", "p.size", "large", "p.api_token", ""))
	v.live(v.find("/runs", `href="/runs/(\d+)"`))
	run, at := w.eventsAfter(t, testFile("commands.jsonl"))
	of := func(line int64) string {
		return fmt.Sprintf("/runs/%d/commands/%d.%d", run, at.Part, at.Seq+line)
	}
	if live := v.live(fmt.Sprint(run)); !strings.Contains(live, `data-load="`+of(8)+`"`) || strings.Contains(live, of(20)) {
		t.Errorf("live:\n%s", live)
	}
	for line, want := range map[int64][]string{
		8:  {"look for the tools tar, gzip", "&#39;s &lt;img src=x onerror=alert(1)&gt;&#39;", "as root · in /srv · with the variables LANG, TOKEN", `<span class="tok-command">exec</span> <span class="tok-string">&#34;</span><span class="tok-variable">$@</span>`, "write /etc/x", "it went away"},
		12: {`<span class="tok-command">file_set</span> absent <span class="tok-string">&#39;/tmp/x y&#39;</span>`, `<span class="tok-command">rm</span>`},
		17: {`<span class="tok-command">uname</span> -a`, "exit code 2"},
		25: {"Nothing recorded"},
	} {
		status, body := v.get(of(line))
		for _, text := range want {
			if status != 200 || !strings.Contains(body, text) {
				t.Errorf("%d: %d, no %q in\n%s", line, status, text, body)
			}
		}
		if strings.Contains(body, "<img") || strings.Contains(body, " of b") || line != 8 && strings.Contains(body, "/srv") {
			t.Errorf("%d: too much in\n%s", line, body)
		}
	}
	v.want("no place", 422, "want the id of an event")(v.get(fmt.Sprintf("/runs/%d/commands/x", run)))
	v.want("no such run", 404, "no such thing")(v.get(fmt.Sprintf("/runs/%d/commands/1.1", run+1000)))
	v.want("add bob", 200, "bob")(v.post("/users", "name", "bob", "password", "a first password"))
	bob := w.signIn("bob", "a first password")
	if status, body := bob.get(of(8)); status == 200 || strings.Contains(body, "/srv") {
		t.Errorf("bob, who may see nothing, sees %d:\n%s", status, body)
	}
}

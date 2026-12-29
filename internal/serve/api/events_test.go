package api

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dihedron/sidera/internal/serve/store"
)

// begin is a run that a worker does.
func (w *furnished) begin() int64 {
	w.t.Helper()
	// its rights count once more when a worker takes it, and then no longer
	w.grant(store.Operator)
	id, err := w.s.Ask(w.t.Context(), w.t.Name(), store.Actor{ID: w.program, Name: "ci-shop"}, w.voyage, store.Apply, nil)
	w.do(err)
	_, err = w.worker.Take(w.t.Context(), w.t.Name())
	w.do(err)
	w.do(w.s.Revoke(w.t.Context(), w.t.Name(), w.admin, store.Subject{User: w.program}, store.Operator, store.Object{Kind: store.OfVoyage, ID: w.voyage}))
	return id
}

// say appends events that a host has a part in.
func (w *furnished) say(run int64, from, to int64) {
	w.t.Helper()
	var events []store.Event
	for seq := from; seq <= to; seq++ {
		events = append(events, store.Event{Part: 1, Seq: seq, Event: json.RawMessage(fmt.Sprintf("{\n \"seq\": %d, \"msg\": \"a\u009b\"}", seq))})
	}
	_, err := w.worker.Append(w.t.Context(), w.t.Name(), run, events)
	w.do(err)
}

func TestEvents(t *testing.T) {
	w := furnish(t)
	w.grant(store.Viewer)
	run := w.begin()
	path := fmt.Sprintf("/api/v1/runs/%d/events", run)
	get := func(q string) (l list[event]) {
		t.Helper()
		a := w.call("GET", path+q, "Bearer "+w.token)
		b, _ := io.ReadAll(a.Body)
		described(t, w.doc, "GET", path, a, b)
		w.do(json.Unmarshal(b, &l))
		return l
	}
	if l := get(""); len(l.Items) != 0 || l.Next != "0.0" {
		t.Errorf("before the first: %+v", l)
	}
	w.say(run, 1, 5)
	l := get("?limit=3&after=0.0")
	if len(l.Items) != 3 || l.Next != "1.3" {
		t.Errorf("%+v", l)
	}
	if l = get("?limit=3&after=" + l.Next); len(l.Items) != 2 || l.Next != "1.5" {
		t.Errorf("while it goes on: %+v", l)
	}
	w.do(w.worker.Finish(t.Context(), t.Name(), run, store.Succeeded, "", 0, nil))
	if l = get("?after=1.4"); len(l.Items) != 1 || l.Next != "" {
		t.Errorf("when it is over: %+v", l)
	}
	w.want("nonsense", 400, "invalid_query")(w.ask("GET", path+"?after=5", ""))
	w.want("no run", 404, "not_found")(w.ask("GET", "/api/v1/runs/0/events", ""))
}

// frames reads a stream to its end: "NAME ID" of each part.
func frames(t *testing.T, r io.Reader, each func(name, id, data string)) {
	t.Helper()
	name, id, data := "", "", ""
	for in := bufio.NewScanner(r); in.Scan(); {
		field, value, _ := strings.Cut(in.Text(), ": ")
		switch field {
		case "event":
			name = value
		case "id":
			id = value
		case "data":
			data = value
		case "":
			if data != "" {
				each(name, id, data)
			}
			name, id, data = "", "", ""
		default:
			t.Errorf("a line %q", in.Text())
		}
	}
}

func TestStream(t *testing.T) {
	w := furnish(t)
	w.grant(store.Viewer)
	server := httptest.NewServer(w.h)
	t.Cleanup(server.Close)
	run := w.begin()
	open := func(last string) *http.Response {
		t.Helper()
		r, err := http.NewRequestWithContext(t.Context(), "GET", fmt.Sprintf("%s/api/v1/runs/%d/events", server.URL, run), nil)
		w.do(err)
		r.Header.Set("Authorization", "Bearer "+w.token)
		r.Header.Set("Accept", "text/event-stream")
		if last != "" {
			r.Header.Set("Last-Event-ID", last)
		}
		a, err := http.DefaultClient.Do(r)
		w.do(err)
		t.Cleanup(func() { _ = a.Body.Close() })
		return a
	}
	w.say(run, 1, 2)
	a := open("")
	if a.StatusCode != 200 || a.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("%d %v", a.StatusCode, a.Header)
	}
	var got []string
	frames(t, a.Body, func(name, id, data string) {
		got = append(got, strings.TrimSpace(name+" "+id))
		switch id {
		case "1.1":
			if data != `{"seq":1,"msg":"a\u009b"}` {
				t.Errorf("%q", data)
			}
		case "1.2": // it comes live
			w.say(run, 3, 3)
		case "1.3":
			w.do(w.worker.Finish(t.Context(), t.Name(), run, store.Succeeded, "", 7, nil))
		}
		var x struct{ Changes int }
		if name == "end" && (json.Unmarshal([]byte(data), &x) != nil || x.Changes != 7) {
			t.Errorf("the end: %s", data)
		}
	})
	if want := []string{"1.1", "1.2", "1.3", "end"}; !slices.Equal(slices.DeleteFunc(got, func(x string) bool { return x == "state" }), want) {
		t.Errorf("%q, want %q", got, want)
	}
	got = nil
	frames(t, open("1.2").Body, func(name, id, _ string) { got = append(got, strings.TrimSpace(name+" "+id)) })
	if !slices.Equal(got, []string{"1.3", "end"}) {
		t.Errorf("after a break: %q", got)
	}
	if a := open("x"); a.StatusCode != 400 {
		t.Errorf("nonsense: %d", a.StatusCode)
	}

	// as many as a program may have open, of a run that has nothing to say
	run = w.begin()
	for i := range following + 1 {
		if a := open(""); (a.StatusCode == 200) != (i < following) || a.StatusCode != 200 && a.StatusCode != 429 {
			t.Errorf("stream %d: %d", i, a.StatusCode)
		}
	}
}

// A stream ends soon after its token does not count any more, and so it does
// when the program may not see the run any more.
func TestStreamEnds(t *testing.T) {
	w := furnish(t)
	w.grant(store.Viewer)
	run := w.begin()
	s := &server{Options: Options{Store: w.s, Account: t.Name(), Source: func(*http.Request) string { return w.source }, Log: w.log}, recheck: 0}
	stream := func(end func() error) {
		t.Helper()
		r := httptest.NewRequestWithContext(t.Context(), "GET", "/", nil)
		r.SetPathValue("id", fmt.Sprint(run))
		r.Header.Set("Authorization", "Bearer "+w.token)
		r.Header.Set("Accept", "text/event-stream")
		over := make(chan struct{})
		go func() {
			defer close(over)
			s.in(s.events)(httptest.NewRecorder(), r)
		}()
		select {
		case <-over:
			t.Fatal("it ends by itself")
		case <-time.After(700 * time.Millisecond):
		}
		w.do(end())
		select {
		case <-over:
		case <-time.After(5 * time.Second):
			t.Error("it goes on")
		}
	}
	ctx, voyage := t.Context(), store.Object{Kind: store.OfVoyage, ID: w.voyage}
	stream(func() error {
		return w.s.Revoke(ctx, t.Name(), w.admin, store.Subject{User: w.program}, store.Viewer, voyage)
	})
	w.grant(store.Viewer)
	stream(func() error { return w.s.SetDisabled(ctx, t.Name(), w.admin, w.program, true) })
}

func TestFleets(t *testing.T) {
	w := furnish(t)
	ctx := t.Context()
	v, err := w.s.VoyageOf(ctx, t.Name(), w.admin, w.voyage)
	w.do(err)
	other, err := w.s.AddProjectFleet(ctx, t.Name(), w.admin, "prod", v.Project, "plugin:lxd")
	w.do(err)
	own, host := fmt.Sprintf("/api/v1/fleets/%d", w.fleet), fmt.Sprintf("/api/v1/fleets/%d/hosts/", w.fleet)
	role := func(r store.Role, fleet int64) {
		t.Helper()
		w.do(w.s.Grant(ctx, t.Name(), w.admin, store.Subject{User: w.program}, r, store.Object{Kind: store.OfFleet, ID: fleet}))
	}
	w.want("unseen", 404, "not_found")(w.ask("GET", own, ""))
	w.want("put unseen", 404, "not_found")(w.ask("PUT", host+"web1", `{}`))
	role(store.Viewer, w.fleet)
	w.want("a viewer puts", 403, "not_allowed")(w.ask("PUT", host+"web1", `{}`))
	w.want("a viewer takes", 403, "not_allowed")(w.ask("DELETE", host+"web1", ""))
	role(store.FleetManager, w.fleet)
	role(store.FleetManager, other)
	w.want("put", 200, "")(w.ask("PUT", host+"web1", `{"address": "192.0.2.7", "vars": {"role": "web"}}`))
	w.want("put again", 200, "")(w.ask("PUT", host+"web1", `{"name": "web1", "address": "192.0.2.8"}`))
	for body, code := range map[string]string{
		`{"name": "web2"}`: "400 invalid_body", `null`: "400 invalid_body", `[]`: "400 invalid_body",
		`{"adress": "192.0.2.7"}`: "422 invalid", `{"password": "hunter2"}`: "422 invalid", `{"address": "a\u0000"}`: "422 invalid",
	} {
		if status, got, _ := w.ask("PUT", host+"web1", body); fmt.Sprint(status, " ", got) != code {
			t.Errorf("%s: %d %s, want %s", body, status, got, code)
		}
	}
	w.want("a fleet of a project", 409, "fleet_of_project")(w.ask("PUT", fmt.Sprintf("/api/v1/fleets/%d/hosts/web1", other), `{}`))
	read := func(path string) string {
		t.Helper()
		a := w.call("GET", path, "Bearer "+w.token)
		b, _ := io.ReadAll(a.Body)
		described(t, w.doc, "GET", path, a, b)
		return string(b)
	}
	if b := read(own); !strings.Contains(b, `"address":"192.0.2.8"`) && !strings.Contains(b, `"address": "192.0.2.8"`) {
		t.Error(b)
	}
	if b := read(fmt.Sprintf("/api/v1/fleets/%d", other)); !strings.Contains(b, `"source":"plugin:lxd"`) || strings.Contains(b, "hosts") {
		t.Error(b)
	}
	if b := read("/api/v1/fleets?limit=1"); !strings.Contains(b, `"prod"`) || !strings.Contains(b, `"next"`) {
		t.Error(b)
	}
	w.want("take", 204, "")(w.ask("DELETE", host+"web1", ""))
	w.want("take again", 404, "not_found")(w.ask("DELETE", host+"web1", ""))
}

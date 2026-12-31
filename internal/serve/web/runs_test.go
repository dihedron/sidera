package web

import (
	"strings"
	"testing"

	"github.com/dihedron/sidera/internal/serve/store"
	"github.com/dihedron/sidera/pkg/engine"
)

// The effect of a course is that of the strongest operation it may call.
func TestEffectOf(t *testing.T) {
	for _, c := range []struct{ effects, text string }{
		{"", "No operations"},
		{"reads", "Read-only"},
		{"reads ensures", "Makes changes"},
		{"ensures acts reads", "Runs actions"},
		{"acts unknown", "Unknown"},
	} {
		m := engine.Module{}
		for _, e := range strings.Fields(c.effects) {
			m.Operations = append(m.Operations, engine.Operation{Name: "x." + e, Effect: e, On: "hosts", Claimed: e == "reads"})
		}
		// each operation once, by its name
		got := effectOf(&engine.Course{Modules: []engine.Module{m, m}})
		if got.Text != c.text || len(got.Operations) != len(m.Operations) || got.Claimed != strings.Contains(c.effects, "reads") {
			t.Errorf("%s: %+v", c.effects, got)
		}
	}
}

// A parameter whose default is a plain text is no secret, whatever its name.
func TestPlainText(t *testing.T) {
	for v, want := range map[any]bool{"secrets": true, "env:TOKEN": false, "": false, nil: false, 3: false} {
		if plainText(v) != want {
			t.Errorf("%v: %v", v, !want)
		}
	}
}

// The description does not repeat the summary, unless that is written another
// way in it, as over two lines.
func TestMore(t *testing.T) {
	for doc, want := range map[string]string{"": "", "Does it.": "", "Does it.\n\nWell.": "Well.", "Does it. Well.": "Well.", "Does\nit.": "Does\nit."} {
		if got := more(&engine.Course{Summary: "Does it.", Doc: doc}); got != want {
			t.Errorf("%q: %q", doc, got)
		}
	}
}

// The page of a voyage says what its course does to all who may see it, and
// has the parameters and the buttons for those who may run it.
func TestAbout(t *testing.T) {
	w := newSite(t)
	v := w.signIn("admin", w.first)
	v.furnish()
	voyage := v.find("/", `href="/voyages/(\d+)"`)
	form := "/voyages/" + voyage + "/form"
	const summary = "Asks a server for a page."
	v.want("read", 200, summary)(v.get(form))
	v.want("the list", 200, `<div class="muted">`+summary+"</div>")(v.get("/"))
	v.want("the page, before it is read again", 200, summary)(v.get("/voyages/" + voyage))

	page := func(v *visitor) (parameters, optional, simulate bool) {
		t.Helper()
		status, body := v.get(form)
		if status != 200 || !strings.Contains(body, summary) {
			t.Errorf("%d\n%s", status, body)
		}
		return strings.Contains(body, "<h2>Parameters</h2>"), strings.Contains(body, "Optional parameters"), strings.Contains(body, `value="simulate"`)
	}
	if parameters, optional, simulate := page(v); !parameters || !optional || !simulate {
		t.Errorf("optional ones only: %v %v %v", parameters, optional, simulate)
	}
	bob := v.signInAs("bob")
	id := v.find("/people", `<option value="user (\d+)">bob<`)
	v.want("grant", 200, "Revoke")(v.post("/grants/add", "who", "user "+id, "role", string(store.Viewer), "on", "voyage "+voyage))
	if parameters, _, simulate := page(bob); parameters || simulate {
		t.Error("a viewer can run it")
	}

	project, fleet := v.find("/voyages/"+voyage+"/edit", `<option value="(\d+)" selected>ops<`), v.find("/voyages/"+voyage+"/edit", `<option value="(\d+)" selected>web<`)
	change := func(params string) {
		t.Helper()
		v.want("edit", 200, "Voyage deploy")(v.post("/voyages/"+voyage, "name", "deploy", "project", project, "file", "main.star", "fleet", fleet, "params", params))
	}
	change("")
	if parameters, optional, simulate := page(v); !parameters || !optional || !simulate {
		t.Errorf("one is required: %v %v %v", parameters, optional, simulate)
	}
	change("url=" + w.courses + "\nsize=small\napi_token=env:SERVE_TOKEN")
	if parameters, _, simulate := page(v); parameters || !simulate {
		t.Errorf("nothing is left to choose: %v %v", parameters, simulate)
	}
}

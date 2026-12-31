package web

import (
	"strings"
	"testing"

	yaml "go.yaml.in/yaml/v3"
)

// The page of a voyage shows the entries of SPIRE to whoever may change it.
func TestEntry(t *testing.T) {
	w := newSite(t)
	admin := w.signIn("admin", w.first)
	admin.furnish()
	voyage := admin.find("/", `href="/voyages/(\d+)"`)
	_, page := admin.get("/voyages/" + voyage)
	if want := "- path: /sidera/ops/deploy/apply\n"; !strings.Contains(page, "Identity in SPIRE") || !strings.Contains(page, want) {
		t.Errorf("no entry:\n%s", page)
	}

	type of struct {
		Path      string
		Selectors []string
	}
	var got []of
	if err := yaml.Unmarshal([]byte(entry("ops", "deploy")), &got); err != nil || len(got) != 2 ||
		got[1].Path != "/sidera/ops/deploy/simulate" || strings.Join(got[1].Selectors, " ") != "sidera:voyage:ops/deploy sidera:mode:simulate" {
		t.Errorf("%+v, %v", got, err)
	}
	if e := entry("ops", "me@home"); e != "" {
		t.Errorf("an ID with @: %s", e)
	}
}

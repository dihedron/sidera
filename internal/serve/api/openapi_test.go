package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/dihedron/openapi-ui/page"
	"go.yaml.in/yaml/v3"
)

// the page of the API is the one that its description gives
func TestUI(t *testing.T) {
	files, err := page.Make("openapi.yaml", openAPI)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range files {
		if is, err := ui.ReadFile("ui/" + name); err != nil || !bytes.Equal(is, want) {
			t.Errorf("ui/%s is not up to date (%v): run go generate ./internal/serve/api", name, err)
		}
	}
}

// document is the description, as plain data.
func document(t *testing.T) map[string]any {
	t.Helper()
	var d map[string]any
	if err := yaml.Unmarshal(openAPI, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

// at follows a path into the document, and references on the way.
func at(d map[string]any, x any, names ...string) any {
	for {
		m, _ := x.(map[string]any)
		if ref, ok := m["$ref"].(string); ok {
			x = at(d, d, strings.Split(strings.TrimPrefix(ref, "#/"), "/")...)
			continue
		}
		if len(names) == 0 {
			return x
		}
		x, names = m[names[0]], names[1:]
	}
}

// check says where a value is not as a schema wants it. It knows the words
// that the document uses, and refuses others.
func check(d map[string]any, schema, v any, where string) (out []string) {
	s, ok := at(d, schema).(map[string]any)
	if !ok {
		return []string{where + ": no schema"}
	}
	say := func(format string, args ...any) { out = append(out, where+": "+fmt.Sprintf(format, args...)) }
	for word, x := range s {
		switch word {
		case "description", "format", "default", "properties":
		case "type":
			_, isObject := v.(map[string]any)
			_, isArray := v.([]any)
			_, isString := v.(string)
			_, isBool := v.(bool)
			n, isNumber := v.(float64)
			if !map[string]bool{"object": isObject, "array": isArray, "string": isString, "boolean": isBool, "integer": isNumber && n == float64(int64(n))}[x.(string)] {
				say("%v is no %s", v, x)
			}
		case "enum":
			y := v
			if n, ok := v.(float64); ok { // YAML has integers, and JSON none
				y = int(n)
			}
			if !slices.Contains(x.([]any), y) {
				say("%v is none of %v", v, x)
			}
		case "required":
			m, _ := v.(map[string]any)
			for _, name := range x.([]any) {
				if _, there := m[name.(string)]; !there {
					say("no %s", name)
				}
			}
		case "items":
			list, _ := v.([]any)
			for i, y := range list {
				out = append(out, check(d, x, y, fmt.Sprintf("%s[%d]", where, i))...)
			}
		case "additionalProperties":
			m, _ := v.(map[string]any)
			for name, y := range m {
				own, _ := s["properties"].(map[string]any)
				if p, there := own[name]; there {
					out = append(out, check(d, p, y, where+"."+name)...)
				} else if x == false {
					say("%s is not described", name)
				} else if x != true {
					out = append(out, check(d, x, y, where+"."+name)...)
				}
			}
		default:
			say("the test does not know the word %s", word)
		}
	}
	return out
}

var number = regexp.MustCompile(`/(voyages|runs|fleets)/[^/]+`)

// described holds an answer against the document.
func described(t *testing.T, d map[string]any, method, path string, a *http.Response, body []byte) {
	t.Helper()
	path, _, _ = strings.Cut(path, "?")
	path = number.ReplaceAllString(path, "/$1/{id}")
	if host, _, ok := strings.Cut(path, "/hosts/"); ok {
		path = host + "/hosts/{name}"
	}
	operation, there := at(d, d, "paths", path, strings.ToLower(method)).(map[string]any)
	answers := operation["responses"]
	kind, _, _ := strings.Cut(a.Header.Get("Content-Type"), ";")
	answer := at(d, answers, fmt.Sprint(a.StatusCode))
	if a.StatusCode >= 400 {
		answer = at(d, d, "components", "responses", "Problem")
	} else if !there {
		t.Errorf("%s %s is not described", method, path)
		return
	}
	if a.StatusCode == http.StatusNoContent {
		if m, ok := answer.(map[string]any); !ok || m["content"] != nil || len(body) > 0 {
			t.Errorf("%s %s: 204 with %q", method, path, body)
		}
		return
	}
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		t.Errorf("%s %s: %v", method, path, err)
		return
	}
	for _, wrong := range check(d, at(d, answer, "content", kind, "schema"), v, "answer") {
		t.Errorf("%s %s: %d: %s", method, path, a.StatusCode, wrong)
	}
}

// Every route is in the document, with what may go wrong, and nothing else is.
func TestDocument(t *testing.T) {
	d := document(t)
	var have, want []string
	ids := map[any]bool{}
	for path, x := range d["paths"].(map[string]any) {
		for method, o := range x.(map[string]any) {
			if method == "parameters" {
				continue
			}
			want = append(want, strings.ToUpper(method)+" "+path)
			if at(d, o, "responses", "default", "content", "application/problem+json", "schema") == nil {
				t.Errorf("%s %s says nothing of errors", method, path)
			}
			ids[at(d, o, "operationId")] = true
		}
	}
	for route := range (&server{}).routes() {
		have = append(have, route)
	}
	slices.Sort(have)
	slices.Sort(want)
	if !slices.Equal(have, want) || len(ids) != len(want) {
		t.Errorf("served %q\ndescribed %q\n%d names", have, want, len(ids))
	}
	codes := at(d, d, "components", "schemas", "Problem", "properties", "code", "enum").([]any)
	for _, k := range known {
		if !slices.Contains(codes, any(k.code)) {
			t.Errorf("the code %s is not described", k.code)
		}
	}
	w := newSite(t)
	a := w.call("GET", "/api/v1/openapi.yaml")
	if b, _ := io.ReadAll(a.Body); a.StatusCode != 200 || string(b) != string(openAPI) || a.Header.Get("Content-Type") != "application/yaml" {
		t.Errorf("%d, %d bytes", a.StatusCode, len(b))
	}
}

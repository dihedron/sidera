package fleet

import (
	_ "embed"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/dihedron/sidera/internal/secret"
)

//go:embed testdata/fleet.json
var fleetJSON []byte

func fromJSON(raw []byte) (*Fleet, error) {
	b := NewBuilder()
	if err := b.AddJSON(raw); err != nil {
		return nil, err
	}
	return b.Build()
}

func TestAddJSON(t *testing.T) {
	f, err := fromJSON(fleetJSON)
	if err != nil {
		t.Fatal(err)
	}
	h := f.Host("web-01")
	if h.Address != "203.0.113.11" || h.Port != 2222 || h.Become != "sudo" || h.Jump != f.Host("bastion") || len(h.HostKeys) != 1 ||
		h.Password.String() != "vault:kv/web#password" || h.BecomePassword.String() != "env:SUDO" || h.SSHKey.String() != "file:secrets/id" {
		t.Errorf("%+v", h)
	}
	want := map[string]any{
		"env": "prod", "port": int64(8080), "ratio": 0.5, "tags": []any{"a", nil, true},
		"db": map[string]any{"user": "app", "password": secret.Ref{Backend: "env", Location: "DB"}},
	}
	if !reflect.DeepEqual(h.Vars, want) {
		t.Errorf("got  %#v\nwant %#v", h.Vars, want)
	}
}

func TestAddJSONRefuses(t *testing.T) {
	for src, want := range map[string]string{
		``:                              "EOF",
		`[]`:                            "array",
		`{"hosts": [{"name": "a"}]} {}`: "after top-level value",
		`{"host": []}`:                  `unknown object member name "host"`,
		`{"hosts": [{"name": "a", "adress": "b"}]}`:                              `"adress"`,
		`{"hosts": [{"name": "a", "name": "b"}]}`:                                "duplicate",
		`{"hosts": [{"name": "a", "vars": {"x": 1, "x": 2}}]}`:                   "duplicate",
		`{"hosts": [{"name": "a"}, {"name": "a"}]}`:                              "declared twice",
		`{"hosts": [{"name": "a", "vars": {"x": 9223372036854775808}}]}`:         "out of range",
		`{"hosts": [{"name": "a", "password": "hunter2"}]}`:                      "host a: password: want a reference",
		`{"hosts": [{"name": "a", "ssh_key": "hunter2"}]}`:                       "host a: ssh_key: want a reference",
		`{"groups": [{"name": "g", "become_password": "hunter2"}]}`:              "group g: become_password: want a reference",
		`{"hosts": [{"name": "a", "vars": {"p": [{"$secret": "hunter2"}]}}]}`:    "variable p: $secret: want a reference",
		`{"groups": [{"name": "g", "vars": {"p": {"$secret": 1}}}]}`:             "variable p: $secret: want a reference",
		`{"hosts": [{"name": "a", "vars": {"p": {"$secret": "env:A", "x":1}}}]}`: "variable p: $secret: want a reference",
		`{"hosts": [{"name": "a", "host_key": "nope"}]}`:                         "host a: host_key line 1",
		`{"hosts": [{"name": "a", "groups": ["g"]}]}`:                            `"g"`,
	} {
		_, err := fromJSON([]byte(src))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s:\ngot  %v\nwant %s", src, err, want)
		} else if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: the error repeats the password: %v", src, err)
		}
	}
}

func FuzzAddJSON(f *testing.F) {
	f.Add(fleetJSON)
	f.Add([]byte(`{"groups": null, "hosts": [{"name": "a", "vars": {"x": {"$secret": "env:A"}}}]}`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		one, err := fromJSON(raw)
		if err != nil {
			return
		}
		two, err := fromJSON(raw)
		if err != nil || fmt.Sprint(one.Describe()) != fmt.Sprint(two.Describe()) {
			t.Errorf("read twice, not the same: %v", err)
		}
	})
}

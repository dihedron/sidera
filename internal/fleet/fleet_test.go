package fleet

import (
	"strings"
	"testing"

	"github.com/dihedron/sidera/internal/secret"
)

// the example fleet of spec §5
func example(t *testing.T) *Fleet {
	t.Helper()
	b := NewBuilder()
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(b.AddGroup("web", map[string]any{"env": "prod", "http_port": 80}, Access{}))
	must(b.AddGroup("db", map[string]any{"env": "prod"}, Access{}))
	must(b.AddGroup("canary", map[string]any{"env": "prod", "drain": true}, Access{}))
	must(b.AddHost(Spec{Name: "web-01", Address: "10.0.1.11", User: "sr", Groups: []string{"web", "canary"}}))
	must(b.AddHost(Spec{Name: "web-02", Address: "10.0.1.12", User: "sr", Groups: []string{"web"}, Vars: map[string]any{"http_port": 8080}}))
	must(b.AddHost(Spec{Name: "db-01", Address: "10.0.2.21", User: "sr", Port: 2222, Groups: []string{"db"}, Vars: map[string]any{"pg_role": "primary"}}))
	inv, err := b.Build()
	must(err)
	return inv
}

func TestBuild(t *testing.T) {
	inv := example(t)
	if names(inv.All()) != "web-01 web-02 db-01" {
		t.Errorf("order: %s", names(inv.All()))
	}
	web02 := inv.Host("web-02")
	if web02 == nil || web02.Vars["http_port"] != int64(8080) || web02.Vars["env"] != "prod" {
		t.Fatalf("%+v", web02)
	}
	if web02.Origin("http_port") != "host web-02" || web02.Origin("env") != "group web" || web02.Origin("nope") != "" {
		t.Errorf("origins %q %q", web02.Origin("http_port"), web02.Origin("env"))
	}
	if inv.Host("db-01").Port != 2222 || inv.Host("web-01").Port != DefaultPort {
		t.Error("ports")
	}
	if inv.Host("nope") != nil {
		t.Error("a missing host was found")
	}
	if names(inv.Group("web")) != "web-01 web-02" || inv.Group("nope").Len() != 0 {
		t.Errorf("group web: %s", names(inv.Group("web")))
	}
	if g := inv.Groups(); strings.Join(g, " ") != "web db canary" {
		t.Errorf("groups %v", g)
	}
	if h := inv.Host("web-01"); strings.Join(h.Groups, " ") != "web canary" || h.Vars["drain"] != true {
		t.Errorf("%+v", h)
	}
}

// two groups of one host disagree on a key: the build fails naming both
func TestConflict(t *testing.T) {
	b := NewBuilder()
	_ = b.AddGroup("web", map[string]any{"env": "prod"}, Access{})
	_ = b.AddGroup("staging", map[string]any{"env": "staging"}, Access{})
	_ = b.AddHost(Spec{Name: "web-01", Groups: []string{"web", "staging"}})
	_, err := b.Build()
	if err == nil {
		t.Fatal("no conflict reported")
	}
	for _, want := range []string{"web-01", `"env"`, "web", "staging"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q does not name %s", err, want)
		}
	}
	// the same value in both groups is no conflict, and the host may override
	b = NewBuilder()
	_ = b.AddGroup("web", map[string]any{"env": "prod", "tags": []any{"a", "b"}}, Access{})
	_ = b.AddGroup("canary", map[string]any{"env": "prod", "tags": []any{"a", "b"}}, Access{})
	_ = b.AddGroup("other", map[string]any{"env": "staging"}, Access{})
	_ = b.AddHost(Spec{Name: "web-01", Groups: []string{"web", "canary"}})
	_ = b.AddHost(Spec{Name: "web-02", Groups: []string{"web", "other"}, Vars: map[string]any{"env": "mixed"}})
	inv, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	if inv.Host("web-02").Vars["env"] != "mixed" || inv.Host("web-02").Origin("env") != "host web-02" {
		t.Errorf("%+v", inv.Host("web-02").Vars)
	}
}

// every conflict is reported, not only the first
func TestAllConflicts(t *testing.T) {
	b := NewBuilder()
	_ = b.AddGroup("a", map[string]any{"x": 1, "y": 1}, Access{})
	_ = b.AddGroup("b", map[string]any{"x": 2, "y": 2}, Access{})
	_ = b.AddHost(Spec{Name: "h1", Groups: []string{"a", "b"}})
	_ = b.AddHost(Spec{Name: "h2", Groups: []string{"a", "b"}})
	_, err := b.Build()
	if err == nil || strings.Count(err.Error(), "\n") != 3 {
		t.Errorf("%v", err)
	}
}

func TestInvalid(t *testing.T) {
	b := NewBuilder()
	for _, c := range []struct {
		name string
		err  error
	}{
		{"empty group", b.AddGroup("", nil, Access{})},
		{"bad group name", b.AddGroup("we b", nil, Access{})},
		{"bad var name", b.AddGroup("g", map[string]any{"bad-key": 1}, Access{})},
		{"bad var type", b.AddGroup("g2", map[string]any{"f": func() {}}, Access{})},
		{"bad nested type", b.AddGroup("g3", map[string]any{"m": map[string]any{"k": struct{}{}}}, Access{})},
		{"empty host", b.AddHost(Spec{})},
		{"bad host name", b.AddHost(Spec{Name: "../x"})},
		{"bad port", b.AddHost(Spec{Name: "h", Port: 70000})},
		{"bad host var", b.AddHost(Spec{Name: "h2", Vars: map[string]any{"1x": 1}})},
	} {
		if c.err == nil {
			t.Errorf("%s: accepted", c.name)
		}
	}
	if err := b.AddGroup("ok", nil, Access{}); err != nil {
		t.Fatal(err)
	}
	if err := b.AddGroup("ok", nil, Access{}); err == nil {
		t.Error("a duplicate group was accepted")
	}
	if err := b.AddHost(Spec{Name: "h3"}); err != nil {
		t.Fatal(err)
	}
	if err := b.AddHost(Spec{Name: "h3"}); err == nil {
		t.Error("a duplicate host was accepted")
	}
	if err := b.AddHost(Spec{Name: "h4", Groups: []string{"ok", "ok"}}); err == nil {
		t.Error("a host in the same group twice was accepted")
	}
	if err := b.AddHost(Spec{Name: "h5", Groups: []string{"missing"}}); err != nil {
		t.Fatal(err) // groups may be declared after their hosts
	}
	if _, err := b.Build(); err == nil || !strings.Contains(err.Error(), `"missing"`) {
		t.Errorf("an unknown group: %v", err)
	}
}

// values are normalised and frozen: the caller's maps do not reach the fleet
func TestValues(t *testing.T) {
	vars := map[string]any{"n": 3, "f": 1.5, "u": uint8(7), "list": []string{"a"}, "m": map[string]any{"k": []any{1, "x"}}, "s": map[string]string{"a": "b"}}
	b := NewBuilder()
	_ = b.AddHost(Spec{Name: "h", Vars: vars})
	inv, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	vars["n"] = 4
	h := inv.Host("h")
	if h.Vars["n"] != int64(3) || h.Vars["u"] != int64(7) || h.Vars["f"] != 1.5 {
		t.Errorf("%#v", h.Vars)
	}
	if l, ok := h.Vars["list"].([]any); !ok || l[0] != "a" {
		t.Errorf("%#v", h.Vars["list"])
	}
	if m, ok := h.Vars["m"].(map[string]any); !ok || m["k"].([]any)[0] != int64(1) {
		t.Errorf("%#v", h.Vars["m"])
	}
	if m, ok := h.Vars["s"].(map[string]any); !ok || m["a"] != "b" {
		t.Errorf("%#v", h.Vars["s"])
	}
}

func TestLimit(t *testing.T) {
	inv := example(t)
	limited, err := inv.Limit("host:web-*")
	if err != nil {
		t.Fatal(err)
	}
	if names(limited.All()) != "web-01 web-02" || names(limited.Group("db")) != "" {
		t.Errorf("all %s, db %s", names(limited.All()), names(limited.Group("db")))
	}
	sel, err := limited.Select("var:env == \"prod\"")
	if err != nil || names(sel) != "web-01 web-02" {
		t.Errorf("%v %s", err, names(sel))
	}
	if limited.LimitExpr() != "host:web-*" || inv.LimitExpr() != "" {
		t.Error("LimitExpr")
	}
	// Host still finds hosts outside the limit: the limit restricts selections
	if limited.Host("db-01") == nil {
		t.Error("Host is limited")
	}
	twice, _ := limited.Limit("group:canary")
	if names(twice.All()) != "web-01" {
		t.Errorf("limits do not compose: %s", names(twice.All()))
	}
	if _, err := inv.Limit("group:"); err == nil {
		t.Error("a bad limit was accepted")
	}
}

func names(s HostSet) string {
	var n []string
	for _, h := range s.Hosts() {
		n = append(n, h.Name)
	}
	return strings.Join(n, " ")
}

func TestAccess(t *testing.T) {
	a, z := secret.Ref{Backend: "env", Location: "A"}, secret.Ref{Backend: "env", Location: "Z"}
	build := func(hosts ...Spec) (*Fleet, error) {
		b := NewBuilder()
		for name, acc := range map[string]Access{
			"dmz": {Jump: "bastion", BecomePassword: a, SSHKey: a}, "same": {Jump: "bastion"}, "other": {Jump: "web", BecomePassword: z},
		} {
			if err := b.AddGroup(name, nil, acc); err != nil {
				t.Fatal(err)
			}
		}
		for _, h := range hosts {
			if err := b.AddHost(h); err != nil {
				return nil, err
			}
		}
		return b.Build()
	}
	inv, err := build(
		Spec{Name: "bastion", Groups: []string{"dmz"}},
		Spec{Name: "web", Groups: []string{"dmz", "same"}},
		Spec{Name: "db", Groups: []string{"dmz", "other"}, Access: Access{Jump: "web", Password: z, BecomePassword: z, SSHKey: z}},
	)
	if err != nil {
		t.Fatal(err)
	}
	bastion, web, db := inv.Host("bastion"), inv.Host("web"), inv.Host("db")
	if bastion.Jump != nil || web.Jump != bastion || db.Jump != web || web.BecomePassword != a || db.BecomePassword != z || db.Password != z || web.SSHKey != a || db.SSHKey != z {
		t.Errorf("%+v\n%+v\n%+v", bastion, web, db)
	}
	if v := inv.Describe()[2]; v.Jump != "web" || v.Password != "env:Z" || v.BecomePassword != "env:Z" || v.SSHKey != "env:Z" {
		t.Errorf("%+v", v)
	}
	if h, err := inv.NewHost(Spec{Name: "new", Access: Access{Jump: "web", SSHKey: a}}); err != nil || h.Jump != web || h.SSHKey != a {
		t.Errorf("%+v, %v", h, err)
	}
	if h, err := inv.NewHost(Spec{Name: "inner", JumpHost: web}); err != nil || h.Jump != web {
		t.Errorf("a jump host value: %v %v", h, err)
	}
	if err := NewBuilder().AddHost(Spec{Name: "x", JumpHost: web}); err == nil {
		t.Error("a jump host value in the fleet")
	}
	if _, err := inv.NewHost(Spec{Name: "new", Access: Access{Jump: "gone"}}); err == nil {
		t.Error("an unknown jump host")
	}
	for want, hosts := range map[string][]Spec{
		"unknown jump host": {{Name: "x", Access: Access{Jump: "gone"}}},
		"own jump host":     {{Name: "x", Access: Access{Jump: "x"}}},
		"form a loop":       {{Name: "x", Access: Access{Jump: "y"}}, {Name: "y", Access: Access{Jump: "x"}}},
		"jump is bastion in group dmz and web in group other": {{Name: "bastion"}, {Name: "web"}, {Name: "x", Groups: []string{"dmz", "other"}}},
	} {
		if _, err := build(hosts...); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("got %v, want %s", err, want)
		}
	}
}

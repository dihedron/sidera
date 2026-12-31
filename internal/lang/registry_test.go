package lang

import (
	"context"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

// fake is a Provider with a manifest only.
type fake struct{ m *pluginv1.Manifest }

func (f fake) Manifest() *pluginv1.Manifest { return f.m }
func (f fake) Call(context.Context, Scope, bool, *pluginv1.CallRequest) (*pluginv1.CallResponse, error) {
	return &pluginv1.CallResponse{}, nil
}
func (f fake) Connect(context.Context, *pluginv1.ConnectRequest) error { return nil }
func (f fake) Disconnect(context.Context, string) error                { return nil }

func typ(k pluginv1.Kind) *pluginv1.Type { return &pluginv1.Type{Kind: k} }

func str(s string) *pluginv1.Value {
	return &pluginv1.Value{Kind: &pluginv1.Value_String_{String_: s}}
}

func TestManifests(t *testing.T) {
	const (
		target  = pluginv1.OperationKind_OPERATION_KIND_TARGET
		api     = pluginv1.OperationKind_OPERATION_KIND_API
		local   = pluginv1.OperationKind_OPERATION_KIND_LOCAL
		connect = pluginv1.OperationKind_OPERATION_KIND_CONNECT
	)
	in := func(fs ...*pluginv1.Field) *pluginv1.Operation {
		return &pluginv1.Operation{Namespace: "a", Name: "b", Kind: local, Input: &pluginv1.Schema{Fields: fs}}
	}
	out := func(fs ...*pluginv1.Field) *pluginv1.Operation {
		return &pluginv1.Operation{Namespace: "a", Name: "b", Kind: local, Output: &pluginv1.Schema{Fields: fs}}
	}
	text := typ(pluginv1.Kind_KIND_STRING)
	deep := text
	for range maxTypeDepth + 1 {
		deep = &pluginv1.Type{Kind: pluginv1.Kind_KIND_LIST, Elem: deep}
	}
	for want, ops := range map[string][]*pluginv1.Operation{
		"invalid operation name":                        {{Namespace: "a b", Name: "x", Kind: local}},
		"a.b: declared twice":                           {{Namespace: "a", Name: "b", Kind: local}, {Namespace: "a", Name: "b", Kind: target}},
		"unknown kind":                                  {{Namespace: "a", Name: "b"}},
		"a.connect: connect is the name":                {{Namespace: "a", Name: "connect", Kind: local}},
		"a.open: connect is the name":                   {{Namespace: "a", Name: "open", Kind: connect}},
		"a.connect is missing":                          {{Namespace: "a", Name: "b", Kind: api}},
		"fused_check is for operations that ensure":     {{Namespace: "a", Name: "b", Kind: local, FusedCheck: true}},
		"a.b: unknown effect 9":                         {{Namespace: "a", Name: "b", Kind: local, Effect: 9}},
		"claimed is for operations":                     {{Namespace: "a", Name: "b", Kind: local, Claimed: true}},
		"changes_controller is for operations on hosts": {{Namespace: "a", Name: "b", Kind: local, Effect: pluginv1.Effect_EFFECT_ENSURES, ChangesController: true}},
		"that change something":                         {{Namespace: "a", Name: "b", Kind: target, Effect: pluginv1.Effect_EFFECT_READS, ChangesController: true}},
		"found_again is a bool argument of":             {{Namespace: "a", Name: "b", Kind: local, FoundAgain: "x", Input: &pluginv1.Schema{Fields: []*pluginv1.Field{{Name: "x", Type: text}}}}},
		"argument of an operation that acts":            {{Namespace: "a", Name: "b", Kind: local, Effect: pluginv1.Effect_EFFECT_ENSURES, FoundAgain: "x", Input: &pluginv1.Schema{Fields: []*pluginv1.Field{{Name: "x", Type: typ(pluginv1.Kind_KIND_BOOL)}}}}},
		"are for operations on hosts":                   {{Namespace: "a", Name: "b", Kind: local, RequiresBecome: true}},
		"default timeout":                               {{Namespace: "a", Name: "b", Kind: local, DefaultTimeout: "soon"}},
		"invalid field name \"_x\"":                     {in(&pluginv1.Field{Name: "_x", Type: text})},
		"a.b.x: field declared twice":                   {in(&pluginv1.Field{Name: "x", Type: text}, &pluginv1.Field{Name: "x", Type: text})},
		"known_after_apply is for outputs":              {in(&pluginv1.Field{Name: "x", Type: text, KnownAfterApply: true})},
		"project_file is for the top-level":             {in(&pluginv1.Field{Name: "x", Type: typ(pluginv1.Kind_KIND_INT), ProjectFile: true})},
		"output: a.b.x: project_file is for":            {out(&pluginv1.Field{Name: "x", Type: text, ProjectFile: true})},
		"a default is for an input":                     {in(&pluginv1.Field{Name: "x", Type: text, Required: true, Default: str("y")})},
		"output: a.b.x: a default is for":               {out(&pluginv1.Field{Name: "x", Type: text, Default: str("y")})},
		"default: a.b.x: want int":                      {in(&pluginv1.Field{Name: "x", Type: typ(pluginv1.Kind_KIND_INT), Default: str("y")})},
		"unknown type":                                  {in(&pluginv1.Field{Name: "x"})},
		"a.b.x: unknown type":                           {in(&pluginv1.Field{Name: "x", Type: typ(pluginv1.Kind_KIND_LIST)})},
		"an enum without values":                        {in(&pluginv1.Field{Name: "x", Type: typ(pluginv1.Kind_KIND_ENUM)})},
		"enum value \"a\" empty or repeated":            {in(&pluginv1.Field{Name: "x", Type: &pluginv1.Type{Kind: pluginv1.Kind_KIND_ENUM, Values: []string{"a", "a"}}})},
		"types nested deeper":                           {in(&pluginv1.Field{Name: "x", Type: deep})},
		"a.b.x: invalid field name":                     {in(&pluginv1.Field{Name: "x", Type: &pluginv1.Type{Kind: pluginv1.Kind_KIND_RECORD, Record: &pluginv1.Schema{Fields: []*pluginv1.Field{{Name: "1"}}}}})},
	} {
		_, err := NewRegistry(fake{&pluginv1.Manifest{Name: "p", Operations: ops}})
		if err == nil || !strings.HasPrefix(err.Error(), "plugin p: ") || !strings.Contains(err.Error(), want) {
			t.Errorf("got %v, want %s", err, want)
		}
	}
	if _, err := NewRegistry(fake{&pluginv1.Manifest{Config: &pluginv1.Schema{Fields: []*pluginv1.Field{{}}}}}); err == nil {
		t.Error("a broken config schema")
	}

	one := &pluginv1.Operation{Namespace: "ns", Name: "x", Kind: local}
	_, err := NewRegistry(fake{&pluginv1.Manifest{Name: "p", Operations: []*pluginv1.Operation{one}}}, fake{&pluginv1.Manifest{Name: "q", Operations: []*pluginv1.Operation{one}}})
	wantErr(t, err, "namespace ns is provided by two plugins, p and q")
}

func TestRegistry(t *testing.T) {
	opt := &pluginv1.Type{Kind: pluginv1.Kind_KIND_OPTIONAL, Elem: typ(pluginv1.Kind_KIND_INT)}
	rec := &pluginv1.Type{Kind: pluginv1.Kind_KIND_RECORD, Record: &pluginv1.Schema{Fields: []*pluginv1.Field{{Name: "k", Required: true, Type: typ(pluginv1.Kind_KIND_SECRET)}}}}
	r, err := NewRegistry(fake{&pluginv1.Manifest{Name: "p", Operations: []*pluginv1.Operation{
		{Namespace: "b", Name: "y", Kind: pluginv1.OperationKind_OPERATION_KIND_LOCAL},
		{Namespace: "a", Name: "x", Kind: pluginv1.OperationKind_OPERATION_KIND_LOCAL, Input: &pluginv1.Schema{Fields: []*pluginv1.Field{
			{Name: "o", Type: &pluginv1.Type{Kind: pluginv1.Kind_KIND_OPTIONAL, Elem: opt}},
			{Name: "d", Type: typ(pluginv1.Kind_KIND_DURATION), Default: str("60s"), Doc: "how long"},
			{Name: "m", Required: true, Type: &pluginv1.Type{Kind: pluginv1.Kind_KIND_MAP, Elem: &pluginv1.Type{Kind: pluginv1.Kind_KIND_LIST, Elem: rec}}},
		}}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if ops := r.Operations(); len(ops) != 2 || ops[0].Name() != "a.x" {
		t.Fatalf("operations %v", ops)
	}
	fs := r.Operation("a.x").Inputs()
	want := []Field{{"o", "optional[int]", "", ""}, {"d", "duration", `"1m0s"`, "how long"}, {"m", "map[string,list[record{k: secret}]]", "", ""}}
	for i, f := range fs {
		if f != want[i] {
			t.Errorf("field %d: %v, want %v", i, f, want[i])
		}
	}
	if r.Operation("a.nope") != nil || r.Operation("nope") != nil || len(r.Operation("b.y").Outputs()) != 0 {
		t.Error("operations that do not exist")
	}
	_, err = r.Ops("c")
	wantErr(t, err, "no plugin provides the namespace (there are: a, b)")
}

func TestDefaults(t *testing.T) {
	s := &pluginv1.Schema{Fields: []*pluginv1.Field{{Name: "a", Type: typ(pluginv1.Kind_KIND_PATH), Default: str("/x//y")}}}
	m, _, err := Settings(s, nil, "", "config")
	if err != nil || m.GetFields()["a"].GetString_() != "/x/y" {
		t.Fatalf("%v, %v", m, err)
	}
	s.Fields = append(s.Fields, &pluginv1.Field{Name: "b", Required: true, Type: typ(pluginv1.Kind_KIND_BOOL)})
	_, _, err = Settings(s, nil, "", "config")
	wantErr(t, err, "config: missing field b")
	s.Fields[0].Name = ""
	_, _, err = Settings(s, nil, "", "config")
	wantErr(t, err, "invalid field name")
}

// FuzzManifest: manifests and results come from plugins (untrusted). Reading
// them never panics, and an output that passes its schema can be sent back.
func FuzzManifest(f *testing.F) {
	m := &pluginv1.Manifest{Name: "p", Operations: []*pluginv1.Operation{{Namespace: "a", Name: "b", Kind: pluginv1.OperationKind_OPERATION_KIND_LOCAL, Output: &pluginv1.Schema{Fields: []*pluginv1.Field{
		{Name: "s", Type: typ(pluginv1.Kind_KIND_STRING)},
		{Name: "r", Type: &pluginv1.Type{Kind: pluginv1.Kind_KIND_RECORD, Record: &pluginv1.Schema{Fields: []*pluginv1.Field{{Name: "k", Type: typ(pluginv1.Kind_KIND_SECRET)}}}}},
	}}}}}
	r := &pluginv1.CallResponse{Output: &pluginv1.Map{Fields: map[string]*pluginv1.Value{
		"s": str("x"), "r": {Kind: &pluginv1.Value_Map{Map: &pluginv1.Map{Fields: map[string]*pluginv1.Value{"k": {}}}}},
	}}, Secrets: map[string][]byte{"r.k": []byte("v")}}
	mb, err := proto.Marshal(m)
	if err != nil {
		f.Fatal(err)
	}
	rb, err := proto.Marshal(r)
	if err != nil {
		f.Fatal(err)
	}
	f.Add(mb, rb)
	f.Fuzz(func(t *testing.T, mb, rb []byte) {
		var m pluginv1.Manifest
		var resp pluginv1.CallResponse
		if proto.Unmarshal(mb, &m) != nil || proto.Unmarshal(rb, &resp) != nil {
			return
		}
		reg, err := NewRegistry(fake{&m})
		if err != nil {
			return
		}
		for _, o := range reg.Operations() {
			o.Inputs()
			o.Outputs()
			rec, err := unwireRecord(o.out, resp.GetOutput(), resp.GetSecrets())
			if err != nil {
				continue
			}
			if _, err := wireRecord(rec, "", map[string]*Secret{}); err != nil {
				t.Fatalf("accepted %s but cannot send it back: %v", rec, err)
			}
		}
	})
}

// A backend of secrets is served by one plugin, and is never a built-in one.
func TestRegistrySecretBackends(t *testing.T) {
	m := func(name string, backends ...string) Provider {
		return fake{&pluginv1.Manifest{Name: name, SecretBackends: backends}}
	}
	signs := func(name string, backends ...string) Provider {
		return fake{&pluginv1.Manifest{Name: name, SecretBackends: backends[1:], CertificateBackends: backends[:1]}}
	}
	// one plugin may do both, and another one may sign for a backend of secrets
	r, err := NewRegistry(m("std"), m("vault-plugin", "vault"), signs("sops-plugin", "vault", "sops", "age"))
	if err != nil {
		t.Fatal(err)
	}
	if got := r.SecretBackends(); len(got) != 3 || got["vault"] != "vault-plugin" || got["age"] != "sops-plugin" {
		t.Fatalf("backends %v", got)
	}
	if got := r.CertificateBackends(); len(got) != 1 || got["vault"] != "sops-plugin" {
		t.Fatalf("signers %v", got)
	}
	for _, c := range []struct {
		ps   []Provider
		want string
	}{
		{[]Provider{m("a", "vault"), m("b", "vault")}, "secret backend vault is provided by two plugins, a and b"},
		{[]Provider{m("a", "env")}, `plugin a: secret backend "env" is built in`},
		{[]Provider{m("a", "Vault")}, `plugin a: invalid secret backend "Vault"`},
		{[]Provider{m("a", "x", "x")}, "secret backend x is provided by two plugins, a and a"},
		{[]Provider{signs("a", "vault"), signs("b", "vault")}, "certificate backend vault is provided by two plugins, a and b"},
		{[]Provider{signs("a", "identity")}, `plugin a: secret backend "identity" is built in`},
	} {
		_, err := NewRegistry(c.ps...)
		wantErr(t, err, c.want)
	}
}

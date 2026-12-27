package lang

import (
	"errors"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"

	"github.com/dihedron/sidera/internal/fleet"
	"github.com/dihedron/sidera/internal/secret"
)

var paramsSrc = testFile("params.star")

func TestParams(t *testing.T) {
	v, _ := mustRun(t, runCase{files: courseFiles(paramsSrc), opts: RunOptions{Params: map[string]string{"name": "x"}}})
	if v.String() != `["staging", 2, 1.0, False, [], "1m30s", "/opt/app", "env:TOKEN", "x"]` {
		t.Fatalf("defaults: %s", v)
	}
	given := map[string]string{"env": "prod", "count": "5", "ratio": "0.5", "dry": "true", "tags": `["a","b"]`, "wait": "5m", "dest": "/srv", "token": "vault:kv/t", "name": "y"}
	v, _ = mustRun(t, runCase{files: courseFiles(paramsSrc), opts: RunOptions{Params: given}})
	if v.String() != `["prod", 5, 0.5, True, ["a", "b"], "5m0s", "/srv", "vault:kv/t", "y"]` {
		t.Fatalf("given: %s", v)
	}
	for kv, want := range map[string]string{
		"env=dev":      `"dev" is not one of staging, prod`,
		"count=x":      "want an integer",
		"ratio=x":      "want a number",
		"dry=yes":      "want true or false",
		"tags=[1]":     "want string, got int",
		"tags=x":       "want JSON",
		"wait=forever": "invalid duration",
		"token=x":      "want backend:location",
		"nope=1":       `unknown parameter "nope" (known: env, count, ratio, dry, tags, wait, dest, token, name)`,
	} {
		k, val, _ := strings.Cut(kv, "=")
		p := map[string]string{"name": "x", k: val}
		_, _, err := course(t, runCase{files: courseFiles(paramsSrc), opts: RunOptions{Params: p}})
		if !errors.Is(err, ErrParams) {
			t.Fatalf("%s: not a parameter error: %v", kv, err)
		}
		wantErr(t, err, want)
	}
	_, _, err := course(t, runCase{files: courseFiles(paramsSrc)})
	wantErr(t, err, `parameter name is required (string)`)
	_, _, err = course(t, runCase{files: courseFiles("def main(ctx):\n    pass\n"), opts: RunOptions{Params: map[string]string{"x": "1"}}})
	wantErr(t, err, "none are declared")

	for src, want := range map[string]string{
		`params(1)`:                       "declared by name",
		`params(a = 1)`:                   "want param.<type>",
		`param.string(enum = [1])`:        "simple strings",
		`param.string(enum = ["a b"])`:    "simple strings",
		`param.string(enum = ["a", "a"])`: "repeated",
		`param.int(default = "x")`:        "want int, got string",
		`param.list(of = "nope")`:         "unknown type",
		`param.secret(default = "x")`:     "want backend:location",
		`param.secret(default = 1)`:       "want secret, got int",
		`param.string(nope = 1)`:          "unexpected keyword",
	} {
		_, _, err := course(t, runCase{files: courseFiles("PARAMS = params(a = " + src + ")\ndef main(ctx):\n    pass\n")})
		if strings.HasPrefix(src, "params(") {
			_, _, err = course(t, runCase{files: courseFiles("PARAMS = " + src + "\ndef main(ctx):\n    pass\n")})
		}
		wantErr(t, err, want)
	}

	dir := project(t, courseFiles(paramsSrc))
	l, _ := NewLoader(LoaderOptions{Root: dir})
	defer func() { _ = l.Close() }()
	p, err := Load(l, filepath.Join(dir, "main.star"), "")
	if err != nil {
		t.Fatal(err)
	}
	d := p.Params.Describe()
	want := ParamInfo{Name: "env", Type: "enum{staging,prod}", Values: []string{"staging", "prod"}, Default: `"staging"`, Plain: "staging", Doc: "where"}
	if len(d) != 9 || !reflect.DeepEqual(d[0], want) || d[7].Plain != "env:TOKEN" || !d[8].Required {
		t.Fatalf("describe %v", d)
	}
	if !strings.Contains(p.Params.String(), "env, count") || p.Params.Type() != "params" {
		t.Fatal("params string")
	}
}

func TestParseParamOptional(t *testing.T) {
	ty, _ := ParseType("optional[int]")
	for raw, want := range map[string]string{"": "None", "3": "3"} {
		v, err := parseParam(ty, raw)
		if err != nil || v.String() != want {
			t.Fatalf("%q: %v %v", raw, v, err)
		}
	}
	ty, _ = ParseType("bytes")
	if v, _ := parseParam(ty, "ab"); v.String() != `b"ab"` {
		t.Fatalf("bytes: %s", v)
	}
	ty, _ = ParseType("map[string,list[int]]")
	if v, err := parseParam(ty, `{"a":[1,2.5]}`); err != nil || v.String() != `{"a": [1, 2.5]}` {
		t.Fatalf("map: %v %v", v, err)
	}
}

func TestRecords(t *testing.T) {
	src := testFile("records.star")
	v, _ := mustRun(t, runCase{files: courseFiles(src)})
	want := `[None, "Endpoint(host = \"db\", port = 5432, tls = None)", {"a": 1.0}, "1h0m0s", "/b", ["x"], True, True, "Endpoint", ["host", "port", "tls"], record_type(Endpoint), "-"]`
	if v.String() != want {
		t.Fatalf("v = %s\nwant %s", v, want)
	}
	for src, want := range map[string]string{
		`E(host = "x")`:                     "E: missing field port",
		`E(host = "x", port = 1, nope = 2)`: "E: unknown field nope (fields: host, port)",
		`E(host = 1, port = 1)`:             "E.host: want string, got int",
		`E("x", 1)`:                         "fields are given by name",
		`E(host = "x", port = 1) < E(host = "x", port = 1)`: "cannot be ordered",
		`{E(host = "x", port = 1): 1}`:                      "cannot be hashed",
		`record("1x", a = "int")`:                           "invalid name",
		`record("X")`:                                       "no fields",
		`record("X", a = 1)`:                                "want a type string or a record type",
		`record("X", a = "list[")`:                          "type expected",
		`F(e = E(host = "x", port = 1), g = G(a = 1))`:      "",
		`F(e = G(a = 1), g = G(a = 1))`:                     "F.e: want E, got G",
		`F(e = 1, g = G(a = 1))`:                            "F.e: want E, got int",
	} {
		prelude := "E = record(\"E\", host = \"string\", port = \"int\")\nG = record(\"G\", a = \"int\")\nF = record(\"F\", e = E, g = G)\n"
		_, _, err := course(t, runCase{files: courseFiles(prelude + "def main(ctx):\n    return " + src + "\n")})
		if want == "" {
			if err != nil {
				t.Fatalf("%s: %v", src, err)
			}
			continue
		}
		wantErr(t, err, want)
	}
	r := &RecordType{name: "R"}
	if h, err := r.Hash(); err != nil || h == 0 || r.Name() != "R" || r.Type() != "record_type" || !bool(r.Truth()) {
		t.Fatal("record type value")
	}
}

func TestTypes(t *testing.T) {
	for in, want := range map[string]string{
		"int":                             "int",
		"list[ map[string, enum{a, b}] ]": "list[map[string,enum{a,b}]]",
		"optional[secret]":                "optional[secret]",
	} {
		ty, err := ParseType(in)
		if err != nil || ty.String() != want {
			t.Fatalf("ParseType(%q) = %v, %v", in, ty, err)
		}
	}
	for in, want := range map[string]string{
		"":                        "type expected",
		"nope":                    "unknown type",
		"list":                    "expected '['",
		"list[int":                "expected ']'",
		"map[int,int]":            "map keys are strings",
		"map[string int]":         "expected ','",
		"map[string,":             "type expected",
		"map":                     "expected '['",
		"enum{}":                  "enum value expected",
		"enum{a":                  "expected '}'",
		"enum":                    "expected '{'",
		"optional[optional[int]]": "says nothing more",
		"int int":                 "unexpected",
		"list[" + strings.Repeat("list[", 20) + "int" + strings.Repeat("]", 21): "nested too deep",
		"optional[":  "type expected",
		"list[nope]": "unknown type",
	} {
		if _, err := ParseType(in); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("ParseType(%q) err = %v, want %q", in, err, want)
		}
	}
	check := func(spec string, v starlark.Value) (starlark.Value, error) {
		ty, err := ParseType(spec)
		if err != nil {
			t.Fatal(err)
		}
		return ty.Check(v, "x")
	}
	for _, c := range []struct {
		spec string
		v    starlark.Value
		want string
	}{
		{"path", starlark.String(""), "invalid path"},
		{"duration", starlark.String("-1s"), "out of range"},
		{"duration", starlark.String("800h"), "out of range"},
		{"list[int]", starlark.String("ab"), "want list[int], got string"},
		{"list[int]", &HostSet{}, "want list[int], got hostset"},
		{"list[int]", starlark.NewList([]starlark.Value{starlark.String("a")}), "x[0]: want int"},
		{"map[string,int]", starlark.NewList(nil), "want map[string,int]"},
		{"map[string,int]", dict(starlark.MakeInt(1), starlark.MakeInt(1)), "key 1 is not a string"},
		{"map[string,int]", dict(starlark.String("a"), starlark.String("b")), `x["a"]: want int`},
		{"enum{a}", starlark.MakeInt(1), "want enum{a}, got int"},
		{"bool", starlark.MakeInt(1), "want bool, got int"},
		{"float", starlark.String("1"), "want float"},
		{"bytes", starlark.String("1"), "want bytes"},
		{"secret", starlark.String("env:X"), "want secret"},
		{"optional[int]", starlark.String("1"), "want int"},
	} {
		if _, err := check(c.spec, c.v); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s.Check(%s) err = %v, want %q", c.spec, c.v, err, c.want)
		}
	}
	if v, err := check("float", starlark.Float(1.5)); err != nil || v != starlark.Float(1.5) {
		t.Fatal("float")
	}
	if v, err := check("optional[int]", starlark.None); err != nil || v != starlark.None {
		t.Fatal("optional none")
	}
}

func dict(k, v starlark.Value) *starlark.Dict {
	d := starlark.NewDict(1)
	_ = d.SetKey(k, v)
	return d
}

func TestFleetStar(t *testing.T) {
	inv := testInv(t)
	h := inv.Host("db-01")
	if h == nil || h.Vars["env"] != "prod" || h.Vars["pw"] != (secret.Ref{Backend: "env", Location: "DB_PW"}) || h.Origin("env") != "group db" {
		t.Fatalf("db-01 = %+v", h)
	}
	if inv.All().Len() != 4 {
		t.Fatal("hosts")
	}
	// Sources merge in order: a second file adds hosts to groups of the first.
	dir := project(t, map[string]string{
		"a.star": `group("web", vars = {"env": "prod"})` + "\n",
		"b.star": "defaults = struct(user = \"sr\", become = \"sudo\")\nhost(\"w1\", groups = [\"web\"], user = defaults.user, become = defaults.become)\n",
	})
	inv, err := LoadFleet([]string{filepath.Join(dir, "a.star"), filepath.Join(dir, "b.star")}, 0)
	if err != nil || inv.Host("w1").User != "sr" || inv.Host("w1").Vars["env"] != "prod" {
		t.Fatalf("merged: %v %v", inv, err)
	}
	for src, want := range map[string]string{
		`load("//x.star", "x")`:           "cannot load modules",
		`host("a", groups = ["nope"])`:    "nope",
		`group("g", vars = {"a": len})`:   "fleet.star:1: group: vars[\"a\"]: cannot use a value of type builtin_function_or_method",
		`group("g", vars = {"1a": 1})`:    "invalid variable name",
		`host("a"); host("a")`:            "a",
		`group("g"); group("g")`:          "g",
		`for i in range(100000000): pass`: "too many steps",
		`host(1)`:                         "want string",
		`group()`:                         "missing argument",
		`parallel`:                        "undefined: parallel",
	} {
		dir := project(t, map[string]string{"fleet.star": src + "\n"})
		_, err := LoadFleet([]string{filepath.Join(dir, "fleet.star")}, 10_000)
		wantErr(t, err, want)
	}
	if _, err := LoadFleet([]string{filepath.Join(t.TempDir(), "missing.star")}, 0); err == nil {
		t.Fatal("missing file accepted")
	}
	big := filepath.Join(t.TempDir(), "big.star")
	if err := os.WriteFile(big, make([]byte, MaxModuleSize+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFleet([]string{big}, 0); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("big fleet: %v", err)
	}
	if _, err := LoadFleet([]string{t.TempDir()}, 0); err == nil {
		t.Fatal("directory accepted")
	}
	if inv, err := LoadFleet(nil, 0); err != nil || inv.All().Len() != 0 {
		t.Fatal("empty fleet")
	}
}

func TestConvert(t *testing.T) {
	v, err := ToStarlark(map[string]any{
		"b": []any{nil, true, 1, int64(2), uint64(3), 1.5, "s", []byte("x"), secret.Ref{Backend: "env", Location: "X"}},
		"a": map[string]any{},
	})
	if err != nil || v.String() != `{"a": {}, "b": [None, True, 1, 2, 3, 1.5, "s", b"x", <secret>]}` {
		t.Fatalf("ToStarlark = %v, %v", v, err)
	}
	if _, err := ToStarlark(struct{}{}); err == nil {
		t.Fatal("struct converted")
	}
	if _, err := ToStarlark([]any{struct{}{}}); err == nil {
		t.Fatal("nested struct converted")
	}
	if _, err := ToStarlark(map[string]any{"a": struct{}{}}); err == nil {
		t.Fatal("nested struct converted")
	}
	deep := any("x")
	for range maxDepth + 2 {
		deep = []any{deep}
	}
	if _, err := ToStarlark(deep); err == nil {
		t.Fatal("deep value converted")
	}
	if sv, _ := ToStarlark(starlark.String("x")); sv != starlark.String("x") {
		t.Fatal("starlark value")
	}

	s := starlarkstruct.FromStringDict(starlark.String("struct"), starlark.StringDict{"a": starlark.Tuple{starlark.MakeInt(1)}})
	p, err := FromStarlark(s, RefuseSecrets)
	if err != nil || p.(map[string]any)["a"].([]any)[0] != int64(1) {
		t.Fatalf("struct: %v %v", p, err)
	}
	sec := &Secret{ref: secret.Ref{Backend: "env", Location: "X"}}
	if p, _ := FromStarlark(sec, KeepSecrets); p != sec.ref {
		t.Fatal("keep")
	}
	if p, _ := FromStarlark(sec, MaskSecrets); p != "<secret>" {
		t.Fatal("mask")
	}
	for _, c := range []struct {
		v    starlark.Value
		want string
	}{
		{sec, "a secret cannot be used here"},
		{starlark.MakeBigInt(new(big.Int).Lsh(big.NewInt(1), 70)), "out of range"},
		{starlark.Float(math.Inf(1)), "no plain value"},
		{starlark.NewList([]starlark.Value{sec}), "[0]: a secret"},
		{dict(starlark.String("k"), sec), `["k"]: a secret`},
		{starlarkstruct.FromStringDict(starlark.String("s"), starlark.StringDict{"a": sec}), ".a: a secret"},
		{starlark.NewSet(1), "cannot use a value of type set"},
		{&Host{}, "cannot use a value of type host"},
	} {
		if _, err := FromStarlark(c.v, RefuseSecrets); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("FromStarlark(%s) err = %v, want %q", c.v.Type(), err, c.want)
		}
	}
	var dv starlark.Value = starlark.String("x")
	for range maxDepth + 2 {
		dv = starlark.NewList([]starlark.Value{dv})
	}
	if _, err := FromStarlark(dv, RefuseSecrets); err == nil {
		t.Fatal("deep value converted")
	}
	if Plain(nil) != nil || Plain(starlark.MakeInt(1)) != int64(1) || Plain(starlark.NewSet(0)) != "set([])" || Plain(sec) != "<secret>" {
		t.Fatal("Plain")
	}
}

func TestValueSurface(t *testing.T) {
	inv := testInv(t)
	h, _ := NewHost(inv.Host("db-01"))
	if h.Fleet() != inv.Host("db-01") || h.Type() != "host" || !bool(h.Truth()) || h.String() != `host("db-01")` {
		t.Fatal("host")
	}
	if v, _ := h.Attr("nope"); v != nil || len(h.AttrNames()) != 11 {
		t.Fatal("host attrs")
	}
	if ok, err := h.CompareSameType(syntaxNEQ, h, 1); err != nil || ok {
		t.Fatal("host !=")
	}
	r := newRuntime(nil, nil, 0, nil)
	set, err := r.hostSet(inv.All())
	if err != nil || set.Set().Len() != 4 || set.Type() != "hostset" {
		t.Fatal("hostset")
	}
	if v, _ := set.Attr("nope"); v != nil {
		t.Fatal("hostset attr")
	}
	if v, err := set.Binary(syntaxSTAR, set, starlark.Left); v != nil || err != nil {
		t.Fatal("hostset *")
	}
	if v, err := set.Binary(syntaxPIPE, starlark.MakeInt(1), starlark.Left); v != nil || err != nil {
		t.Fatal("hostset | int")
	}
	if v, _ := set.Binary(syntaxMINUS, set, starlark.Right); v.(*HostSet).Len() != 0 {
		t.Fatal("hostset right minus")
	}
	if _, err := NewHost(&fleet.Host{Name: "x", Vars: map[string]any{"a": struct{}{}}}); err == nil {
		t.Fatal("bad vars")
	}
	if _, err := r.hostSet(fleet.NewHostSet(&fleet.Host{Name: "x", Vars: map[string]any{"a": struct{}{}}})); err == nil {
		t.Fatal("bad host in set")
	}
	o := attrs("x", map[string]starlark.Value{"b": starlark.MakeInt(1), "a": starlark.None})
	if o.String() != "x(a = None, b = 1)" || o.Type() != "x" || !bool(o.Truth()) {
		t.Fatalf("object %s", o)
	}
	if _, err := o.Hash(); err == nil {
		t.Fatal("object hash")
	}
	f := &Future{}
	_ = f
	for _, v := range []starlark.Value{&Secret{}, set, &PerHost{}, &Future{}, &Param{typ: &Type{kind: "int"}}, &Params{}, &Fleet{}, &Record{typ: &RecordType{name: "R"}}} {
		v.Freeze()
		if _, err := v.Hash(); err == nil {
			t.Fatalf("%s hashed", v.Type())
		}
		_ = v.Truth()
		_ = v.Type()
	}
	if (&Param{typ: &Type{kind: "int"}}).String() != "param(int)" || (&Fleet{}).String() != "fleet()" {
		t.Fatal("strings")
	}
	if v, _ := (&Secret{}).Attr("nope"); v != nil {
		t.Fatal("secret attr")
	}
	if (&Secret{ref: secret.Ref{Backend: "env", Location: "X"}}).Ref().String() != "env:X" {
		t.Fatal("secret ref")
	}
	if v, _ := (&Fleet{r: r}).Attr("nope"); v != nil {
		t.Fatal("fleet attr")
	}
	if v, _ := (&PerHost{}).Attr("nope"); v != nil {
		t.Fatal("perhost attr")
	}
	if !identifierish("a.b-c") || identifierish("") || identifier("") || identifier("1a") {
		t.Fatal("identifiers")
	}
	if errorValue(errors.New("plain")).(*object).fields["kind"] != starlark.String("error") {
		t.Fatal("plain error kind")
	}
}

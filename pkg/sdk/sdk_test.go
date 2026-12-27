package sdk

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

type inner struct {
	Key Secret `sidera:"key"`
	N   uint8  `sidera:"n"`
}

type all struct {
	B    bool              `sidera:"b"`
	I    int8              `sidera:"i"`
	U    uint64            `sidera:"u"`
	F    float64           `sidera:"f"`
	S    string            `sidera:"s"`
	P    Path              `sidera:"p"`
	D    time.Duration     `sidera:"d"`
	Raw  []byte            `sidera:"raw"`
	Sec  Secret            `sidera:"sec"`
	Opt  *int              `sidera:"opt"`
	OptS *Secret           `sidera:"opts"`
	L    []inner           `sidera:"l"`
	M    map[string]inner  `sidera:"m"`
	MS   map[string]string `sidera:"ms"`
	R    inner             `sidera:"r"`
}

// What encode writes, decode reads back; secrets travel apart.
func TestCodec(t *testing.T) {
	n, s := 7, Secret("opt-secret")
	v := all{true, -3, 9, 1.5, "s", "/p", time.Minute, []byte{0, 255}, Secret("top"), &n, &s,
		[]inner{{Secret("l0"), 1}}, map[string]inner{"a.b": {Secret("mab"), 2}}, map[string]string{"x": "y"}, inner{Secret("rk"), 3}}
	m, secrets, err := encode(v, false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(m.String(), "l0") || len(secrets) != 5 || string(secrets[`m["a.b"].key`]) != "mab" || string(secrets["l[0].key"]) != "l0" {
		t.Fatalf("secrets %v in %v", secrets, m)
	}
	back, err := decode[all](m, secrets)
	if err != nil || !reflect.DeepEqual(v, back) {
		t.Fatalf("%+v, %v", back, err)
	}
	zero, err := decode[all](&pluginv1.Map{}, nil)
	if err != nil || !reflect.DeepEqual(zero, all{}) {
		t.Fatalf("%+v, %v", zero, err)
	}
	if _, err := schemaOf[all](false); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprintf("%v %#v", v.Sec, v.Sec) != "<secret> <secret>" {
		t.Error("a secret prints")
	}
	if _, _, err := encode(all{U: math.MaxUint64}, false); err == nil {
		t.Error("encoded an integer beyond int64")
	}
	if m, _, _ := encode(all{S: "\xff"}, false); m.GetFields()["s"].GetString_() != "\uFFFD" {
		t.Error("invalid UTF-8 kept")
	}
}

func TestDecodeErrors(t *testing.T) {
	integer := &pluginv1.Value{Kind: &pluginv1.Value_Int{Int: 300}}
	text := &pluginv1.Value{Kind: &pluginv1.Value_String_{String_: "x"}}
	list := func(v *pluginv1.Value) *pluginv1.Value {
		return &pluginv1.Value{Kind: &pluginv1.Value_List{List: &pluginv1.List{Items: []*pluginv1.Value{v}}}}
	}
	dict := func(k string, v *pluginv1.Value) *pluginv1.Value {
		return &pluginv1.Value{Kind: &pluginv1.Value_Map{Map: &pluginv1.Map{Fields: map[string]*pluginv1.Value{k: v}}}}
	}
	for _, c := range []struct {
		field string
		v     *pluginv1.Value
		want  string
	}{
		{"i", integer, "i: 300 is out of range"},
		{"u", &pluginv1.Value{Kind: &pluginv1.Value_Int{Int: -1}}, "u: -1 is out of range"},
		{"s", integer, "s: cannot read"},
		{"b", text, "b: cannot read"},
		{"d", text, "d: time: invalid duration"},
		{"d", integer, "d: cannot read"},
		{"s", &pluginv1.Value{Kind: &pluginv1.Value_Bool{}}, "s: cannot read"},
		{"s", &pluginv1.Value{Kind: &pluginv1.Value_Float{}}, "s: cannot read"},
		{"s", &pluginv1.Value{Kind: &pluginv1.Value_Bytes{}}, "s: cannot read"},
		{"s", list(text), "s: cannot read"},
		{"s", dict("a", text), "s: cannot read"},
		{"l", list(dict("n", text)), "l[0].n: cannot read"},
		{"m", dict("k", dict("n", integer)), `m["k"].n: 300 is out of range`},
	} {
		_, err := decode[all](&pluginv1.Map{Fields: map[string]*pluginv1.Value{c.field: c.v}}, nil)
		if err == nil || !strings.HasPrefix(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %s", c.field, err, c.want)
		}
	}
}

func TestSchemaErrors(t *testing.T) {
	type loop struct {
		Next []loop `sidera:"next"` //nolint:unused // only its type matters
	}
	check := func(want string, f func() (*pluginv1.Schema, error)) {
		t.Helper()
		if _, err := f(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("got %v, want %s", err, want)
		}
	}
	in := false
	check("not a struct", func() (*pluginv1.Schema, error) { return schemaOf[int](in) })
	check("no sidera tag", func() (*pluginv1.Schema, error) { return schemaOf[struct{ A int }](in) })
	check("not exported", func() (*pluginv1.Schema, error) {
		return schemaOf[struct {
			a int `sidera:"a"`
		}](in)
	})
	check("no name", func() (*pluginv1.Schema, error) {
		return schemaOf[struct {
			A int `sidera:",required"`
		}](in)
	})
	check("unknown option", func() (*pluginv1.Schema, error) {
		return schemaOf[struct {
			A int `sidera:"a,requird"`
		}](in)
	})
	check("enum needs a string", func() (*pluginv1.Schema, error) {
		return schemaOf[struct {
			A int `sidera:"a,enum=x"`
		}](in)
	})
	check("not one of x, y", func() (*pluginv1.Schema, error) {
		return schemaOf[struct {
			A string `sidera:"a,enum=x|y,default=z"`
		}](in)
	})
	check("no default for this type", func() (*pluginv1.Schema, error) {
		return schemaOf[struct {
			A Secret `sidera:"a,default=z"`
		}](in)
	})
	for _, f := range []func() (*pluginv1.Schema, error){
		func() (*pluginv1.Schema, error) {
			return schemaOf[struct {
				A int `sidera:"a,default=z"`
			}](in)
		},
		func() (*pluginv1.Schema, error) {
			return schemaOf[struct {
				A bool `sidera:"a,default=z"`
			}](in)
		},
		func() (*pluginv1.Schema, error) {
			return schemaOf[struct {
				A time.Duration `sidera:"a,default=z"`
			}](in)
		},
	} {
		check("default \"z\"", f)
	}
	check("known_after_apply is for", func() (*pluginv1.Schema, error) {
		return schemaOf[struct {
			A int `sidera:"a,known_after_apply"`
		}](in)
	})
	for _, f := range []func() (*pluginv1.Schema, error){
		func() (*pluginv1.Schema, error) {
			return schemaOf[struct {
				A int `sidera:"a,project_file"`
			}](in)
		},
		func() (*pluginv1.Schema, error) {
			return schemaOf[struct {
				A string `sidera:"a,project_file"`
			}](true)
		},
	} {
		check("project_file is for the top-level string fields of inputs", f)
	}
	if s, err := schemaOf[struct {
		A string `sidera:"a,project_file"`
	}](in); err != nil || !s.GetFields()[0].GetProjectFile() {
		t.Errorf("project_file: %v, %v", s, err)
	}
	check("are for inputs", func() (*pluginv1.Schema, error) {
		return schemaOf[struct {
			A int `sidera:"a,required"`
		}](true)
	})
	check("has no schema type", func() (*pluginv1.Schema, error) {
		return schemaOf[struct {
			A chan int `sidera:"a"`
		}](in)
	})
	check("has no schema type", func() (*pluginv1.Schema, error) {
		return schemaOf[struct {
			A map[int]int `sidera:"a"`
		}](in)
	})
	check("nested deeper", func() (*pluginv1.Schema, error) { return schemaOf[loop](in) })
}

type empty struct{}

func TestPluginErrors(t *testing.T) {
	apply := func(Ctx, empty, Plan[empty]) (empty, error) { return empty{}, nil }
	fused := func(Ctx, Host, empty) (Plan[empty], error) { return Plan[empty]{}, nil }
	type bad struct{ A int }
	for want, p := range map[string]*Plugin{
		"n: operation 1: an operation that ensures or reads needs a Check": {Namespaces: []Namespace{{Name: "n", Operations: []Operation{LocalOp[empty, empty]{Effect: Ensures, Apply: apply}}}}},
		"an operation that reads has a Check only":                         {Namespaces: []Namespace{{Operations: []Operation{LocalOp[empty, empty]{Effect: Reads, Apply: apply, Check: func(Ctx, empty) (Plan[empty], error) { return Plan[empty]{}, nil }}}}}},
		"a Fused operation ensures":                                        {Namespaces: []Namespace{{Operations: []Operation{TargetOp[empty, empty]{Fused: fused}}}}},
		"no Apply":                                                         {Namespaces: []Namespace{{Operations: []Operation{LocalOp[empty, empty]{}}}}},
		"input: field A":                                                   {Namespaces: []Namespace{{Operations: []Operation{LocalOp[bad, empty]{Apply: func(Ctx, bad, Plan[empty]) (empty, error) { return empty{}, nil }}}}}},
		"output: field A":                                                  {Namespaces: []Namespace{{Operations: []Operation{LocalOp[empty, bad]{Apply: func(Ctx, empty, Plan[bad]) (bad, error) { return bad{}, nil }}}}}},
		"n.connect: no Connect":                                            {Namespaces: []Namespace{{Name: "n", Connect: Endpoint[int, empty]{}}}},
		"n.connect: input":                                                 {Namespaces: []Namespace{{Name: "n", Connect: Endpoint[int, bad]{Connect: func(context.Context, bad) (int, error) { return 0, nil }}}}},
		"config: field A":                                                  {Config: Settings[bad](nil)},
		"fleet: field A":                                                   {Fleet: FleetList[bad](nil)},
	} {
		p.Sidera = "[0.1.0,)"
		if _, _, err := InProcess(p, pluginv1.UnimplementedExecutorServer{}, pluginv1.UnimplementedEventsServer{}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("got %v, want %s", err, want)
		}
	}
}

// A plugin says which versions of sidera it works with, or is not served.
func TestPluginSidera(t *testing.T) {
	for _, r := range []string{"", "1.0.0", "[2.0.0,1.0.0)"} {
		if _, _, err := InProcess(&Plugin{Name: "p", Sidera: r}, pluginv1.UnimplementedExecutorServer{}, pluginv1.UnimplementedEventsServer{}); err == nil || !strings.Contains(err.Error(), "Plugin.Sidera") {
			t.Errorf("%q: %v", r, err)
		}
	}
	pr, err := newProvider(&Plugin{Name: "p", Sidera: "[0.12.0,)"})
	if err != nil || pr.manifest.GetSidera() != "[0.12.0,)" {
		t.Errorf("manifest %v, %v", pr, err)
	}
}

type settings struct {
	Region string `sidera:"region,required"`
}

// The parts of the protocol the engine's own tests do not reach.
func TestProvider(t *testing.T) {
	var region string
	closed := 0
	p := &Plugin{
		Sidera: "[0.1.0,)",
		Config: Settings[settings](func(_ context.Context, s settings) error {
			region = s.Region
			if region == "" {
				return errors.New("no region")
			}
			return nil
		}),
		Fleet: FleetList[empty](func(context.Context, empty) (*Fleet, error) {
			switch region {
			case "none":
				return nil, nil
			case "odd":
				return &Fleet{Hosts: []FleetHost{{Name: "h", Vars: map[string]any{"x": []any{struct{}{}}}}}}, nil
			case "oddgroup":
				return &Fleet{Groups: []FleetGroup{{Name: "g", Vars: map[string]any{"x": map[string]any{"y": uint(1)}}}}}, nil
			}
			return nil, errors.New("cannot list " + region)
		}),
		Namespaces: []Namespace{{
			Name: "n",
			Connect: Endpoint[int, empty]{
				Connect:    func(context.Context, empty) (int, error) { return 1, nil },
				Disconnect: func(context.Context, int) error { closed++; return nil },
			},
			Operations: []Operation{
				APIOp[string, empty, empty]{Name: "wrong", Apply: func(Ctx, string, empty, Plan[empty]) (empty, error) { return empty{}, nil }},
				APIOp[int, empty, empty]{Name: "op", Apply: func(Ctx, int, empty, Plan[empty]) (empty, error) { return empty{}, nil }},
			},
		}},
	}
	conn, stop, err := InProcess(p, pluginv1.UnimplementedExecutorServer{}, pluginv1.UnimplementedEventsServer{})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	ctx := t.Context()
	c, inv := pluginv1.NewProviderClient(conn), pluginv1.NewFleetSourceClient(conn)
	want := func(err error, text string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), text) {
			t.Errorf("got %v, want %s", err, text)
		}
	}
	configure := func(r string) error {
		_, err := c.Configure(ctx, &pluginv1.ConfigureRequest{Config: &pluginv1.Map{Fields: map[string]*pluginv1.Value{"region": {Kind: &pluginv1.Value_String_{String_: r}}}}})
		return err
	}
	_, err = c.Check(ctx, &pluginv1.CallRequest{Operation: "n.op"})
	want(err, "not configured")
	want(configure(""), "no region")
	for r, text := range map[string]string{"x": "cannot list x", "odd": `host h vars["x"][0]: a variable cannot hold`, "oddgroup": "cannot hold a uint"} {
		if err := configure(r); err != nil {
			t.Fatal(err)
		}
		_, err = inv.List(ctx, &pluginv1.ListRequest{})
		want(err, text)
	}
	if err := configure("none"); err != nil {
		t.Fatal(err)
	}
	if l, err := inv.List(ctx, &pluginv1.ListRequest{}); err != nil || len(l.GetHosts()) != 0 {
		t.Errorf("%v, %v", l, err)
	}

	_, err = c.Check(ctx, &pluginv1.CallRequest{Operation: "n.nope"})
	want(err, "no operation")
	_, err = c.Connect(ctx, &pluginv1.ConnectRequest{Namespace: "nope"})
	want(err, "has no endpoints")
	_, err = c.Apply(ctx, &pluginv1.CallRequest{Operation: "n.op", EndpointId: "e"})
	want(err, "is not connected")
	if _, err := c.Connect(ctx, &pluginv1.ConnectRequest{Namespace: "n", EndpointId: "e"}); err != nil {
		t.Fatal(err)
	}
	if r, err := c.Check(ctx, &pluginv1.CallRequest{Operation: "n.op", EndpointId: "e"}); err != nil || !r.GetChanged() {
		t.Errorf("Check of an operation without one: %v, %v", r, err)
	}
	r, err := c.Apply(ctx, &pluginv1.CallRequest{Operation: "n.wrong", EndpointId: "e"})
	if err != nil || !strings.Contains(r.GetError().GetMessage(), "wants a string") {
		t.Errorf("%v, %v", r, err)
	}
	if _, err := c.Shutdown(ctx, &pluginv1.ShutdownRequest{}); err != nil || closed != 1 {
		t.Errorf("Shutdown: %v, closed %d", err, closed)
	}
}

func TestFromStatus(t *testing.T) {
	if FromStatus(nil) != nil {
		t.Error("nil")
	}
	if err := FromStatus(status.Error(codes.Internal, "x")); err.Error() != "x" {
		t.Errorf("%v", err)
	}
	s, err := status.New(codes.Unknown, "y").WithDetails(&pluginv1.Error{Kind: "k", Message: "y"})
	if err != nil {
		t.Fatal(err)
	}
	var e *Error
	if !errors.As(FromStatus(s.Err()), &e) || e.Kind != "k" {
		t.Errorf("%v", e)
	}
}

func TestOutput(t *testing.T) {
	o := &Output{ExitCode: 1, Stderr: []byte(strings.Repeat("é", 400)), Records: []Record{
		{"out", "k", []byte("v")}, {"diff", "-", []byte("a")}, {"diff", "-", []byte("b")}, {"changed", "-", []byte("true")},
	}}
	if o.Get("k") != "v" || o.Get("none") != "" || o.Diff() != "a\nb\n" || !o.Changed() || (&Output{}).Changed() {
		t.Errorf("%+v", o)
	}
	if got := Tail("xé", 1); got != "..." {
		t.Errorf("%q", got)
	}
	if got := Tail("aéb", 3); got != "...éb" {
		t.Errorf("%q", got)
	}
	if err := o.Err(); err == nil || !strings.Contains(err.Error(), "exit code 1: ...é") {
		t.Errorf("%v", err)
	}
	if err := (&Output{}).Err(); err != nil {
		t.Error(err)
	}
}

// What an operation says once the deadline has passed is a timeout, and not an
// answer: the engine's own timer may not have fired yet.
func TestLate(t *testing.T) {
	failed := errors.New("half done")
	pr := &provider{
		events: pluginv1.NewEventsClient(nil),
		ops: map[string]*operation{"n.op": {apply: func(Ctx, any, *pluginv1.CallRequest) (*pluginv1.CallResponse, error) {
			return nil, failed
		}}},
		connectors: map[string]*connector{"n": {connect: func(context.Context, *pluginv1.Map, map[string][]byte) (any, error) {
			return nil, failed
		}}},
	}
	for after, want := range map[time.Duration]codes.Code{time.Hour: codes.OK, -time.Second: codes.DeadlineExceeded} {
		ctx, cancel := context.WithTimeout(t.Context(), after)
		r, err := pr.Apply(ctx, &pluginv1.CallRequest{Operation: "n.op"})
		if status.Code(err) != want || (err == nil) != (r.GetError().GetMessage() == "half done") {
			t.Errorf("Apply, %s left: %v, %v", after, r, err)
		}
		c, err := pr.Connect(ctx, &pluginv1.ConnectRequest{Namespace: "n"})
		if status.Code(err) != want || (err == nil) != (c.GetError().GetMessage() == "half done") {
			t.Errorf("Connect, %s left: %v, %v", after, c, err)
		}
		cancel()
	}
}

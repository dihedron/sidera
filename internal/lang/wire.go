package lang

import (
	"fmt"
	"maps"
	"slices"
	"unicode/utf8"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"

	"github.com/dihedron/sidera/internal/secret"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

// maxTypeDepth bounds the nesting of a manifest's types.
const maxTypeDepth = 16

var simpleKinds = map[pluginv1.Kind]string{
	pluginv1.Kind_KIND_BOOL:     "bool",
	pluginv1.Kind_KIND_INT:      "int",
	pluginv1.Kind_KIND_FLOAT:    "float",
	pluginv1.Kind_KIND_STRING:   "string",
	pluginv1.Kind_KIND_BYTES:    "bytes",
	pluginv1.Kind_KIND_SECRET:   "secret",
	pluginv1.Kind_KIND_PATH:     "path",
	pluginv1.Kind_KIND_DURATION: "duration",
}

// typeFrom reads a type of a manifest, which is untrusted.
func typeFrom(t *pluginv1.Type, at string, output bool, depth int) (*Type, error) {
	if depth > maxTypeDepth {
		return nil, fmt.Errorf("%s: types nested deeper than %d", at, maxTypeDepth)
	}
	if k, ok := simpleKinds[t.GetKind()]; ok {
		return &Type{kind: k}, nil
	}
	switch t.GetKind() {
	case pluginv1.Kind_KIND_ENUM:
		vs := t.GetValues()
		if len(vs) == 0 {
			return nil, fmt.Errorf("%s: an enum without values", at)
		}
		for i, v := range vs {
			if v == "" || slices.Contains(vs[:i], v) {
				return nil, fmt.Errorf("%s: enum value %q empty or repeated", at, v)
			}
		}
		return &Type{kind: "enum", values: vs}, nil
	case pluginv1.Kind_KIND_LIST, pluginv1.Kind_KIND_MAP, pluginv1.Kind_KIND_OPTIONAL:
		e, err := typeFrom(t.GetElem(), at, output, depth+1)
		if err != nil {
			return nil, err
		}
		kind := map[pluginv1.Kind]string{pluginv1.Kind_KIND_LIST: "list", pluginv1.Kind_KIND_MAP: "map", pluginv1.Kind_KIND_OPTIONAL: "optional"}[t.GetKind()]
		if kind == "optional" && e.kind == "optional" {
			return e, nil
		}
		return &Type{kind: kind, elem: e}, nil
	case pluginv1.Kind_KIND_RECORD:
		r, err := schemaFrom(t.GetRecord(), at, output, depth+1)
		if err != nil {
			return nil, err
		}
		return &Type{kind: "record", record: r}, nil
	}
	return nil, fmt.Errorf("%s: unknown type %s", at, t.GetKind())
}

// schemaFrom reads a schema of a manifest as a record type named at.
func schemaFrom(s *pluginv1.Schema, at string, output bool, depth int) (*RecordType, error) {
	rt := &RecordType{name: at, types: map[string]*Type{}, wire: true, defaults: map[string]starlark.Value{}}
	for _, f := range s.GetFields() {
		n := f.GetName()
		path := at + "." + n
		switch {
		case !identifier(n) || n[0] == '_':
			return nil, fmt.Errorf("%s: invalid field name %q", at, n)
		case rt.types[n] != nil:
			return nil, fmt.Errorf("%s: field declared twice", path)
		case f.GetKnownAfterApply() && !output:
			return nil, fmt.Errorf("%s: known_after_apply is for outputs", path)
		case f.GetProjectFile() && (output || depth > 0 || f.GetType().GetKind() != pluginv1.Kind_KIND_STRING):
			return nil, fmt.Errorf("%s: project_file is for the top-level string fields of inputs", path)
		case f.GetDefault() != nil && (output || f.GetRequired()):
			return nil, fmt.Errorf("%s: a default is for an input that is not required", path)
		}
		t, err := typeFrom(f.GetType(), path, output, depth)
		if err != nil {
			return nil, err
		}
		if f.GetDefault() != nil {
			v, err := unwire(t, f.GetDefault(), path, nil, "", 0)
			if err == nil {
				v, err = t.Check(v, path)
			}
			if err != nil {
				return nil, fmt.Errorf("default: %w", err)
			}
			v.Freeze()
			rt.defaults[n] = v
		} else if !output && !f.GetRequired() && t.kind != "optional" {
			t = &Type{kind: "optional", elem: t}
		}
		rt.fields = append(rt.fields, n)
		rt.types[n] = t
	}
	return rt, nil
}

// fieldsOf returns the fields of a dict with string keys, a struct or a
// record.
func fieldsOf(v starlark.Value) (map[string]starlark.Value, bool) {
	out := map[string]starlark.Value{}
	switch x := v.(type) {
	case *starlark.Dict:
		for _, kv := range x.Items() {
			k, ok := kv[0].(starlark.String)
			if !ok {
				return nil, false
			}
			out[string(k)] = kv[1]
		}
	case *starlarkstruct.Struct:
		for _, n := range x.AttrNames() {
			out[n], _ = x.Attr(n) // a name it has just listed
		}
	case *Record:
		return x.values, true
	default:
		return nil, false
	}
	return out, true
}

// within is the place of a field in what surrounds it, as in a.b.
func within(at, name string) string {
	if at == "" {
		return name
	}
	return at + "." + name
}

// wireRecord converts a validated record for a plugin; the secrets it holds
// go into secrets, by field path, and leave None in their place.
func wireRecord(r *Record, at string, secrets map[string]*Secret) (*pluginv1.Map, error) {
	m := &pluginv1.Map{Fields: make(map[string]*pluginv1.Value, len(r.typ.fields))}
	for _, f := range r.typ.fields {
		v, err := wireValue(r.values[f], within(at, f), secrets)
		if err != nil {
			return nil, err
		}
		m.Fields[f] = v
	}
	return m, nil
}

// wireValue turns a value into the form that goes to a plugin. A secret
// leaves an empty value at its place, and is put into secrets under that
// place: who sends the message reads it and passes it apart from the rest, so
// that nothing that shows arguments can show it.
func wireValue(v starlark.Value, at string, secrets map[string]*Secret) (*pluginv1.Value, error) {
	switch x := v.(type) {
	case starlark.NoneType:
		return &pluginv1.Value{}, nil
	case starlark.Bool:
		return &pluginv1.Value{Kind: &pluginv1.Value_Bool{Bool: bool(x)}}, nil
	case starlark.Int:
		i, ok := x.Int64()
		if !ok {
			return nil, fmt.Errorf("%s: integer %s out of range", at, x)
		}
		return &pluginv1.Value{Kind: &pluginv1.Value_Int{Int: i}}, nil
	case starlark.Float:
		return &pluginv1.Value{Kind: &pluginv1.Value_Float{Float: float64(x)}}, nil
	case starlark.String:
		if !utf8.ValidString(string(x)) {
			return nil, fmt.Errorf("%s: not valid UTF-8", at)
		}
		return &pluginv1.Value{Kind: &pluginv1.Value_String_{String_: string(x)}}, nil
	case starlark.Bytes:
		return &pluginv1.Value{Kind: &pluginv1.Value_Bytes{Bytes: []byte(x)}}, nil
	case *Secret:
		secrets[at] = x
		return &pluginv1.Value{}, nil
	case *starlark.List:
		l := &pluginv1.List{Items: make([]*pluginv1.Value, x.Len())}
		for i := range l.Items {
			e, err := wireValue(x.Index(i), fmt.Sprintf("%s[%d]", at, i), secrets)
			if err != nil {
				return nil, err
			}
			l.Items[i] = e
		}
		return &pluginv1.Value{Kind: &pluginv1.Value_List{List: l}}, nil
	case *starlark.Dict:
		m := &pluginv1.Map{Fields: make(map[string]*pluginv1.Value, x.Len())}
		for _, kv := range x.Items() {
			k, _ := kv[0].(starlark.String) // the schema has string keys only
			if !utf8.ValidString(string(k)) {
				return nil, fmt.Errorf("%s: key %q is not valid UTF-8", at, string(k))
			}
			e, err := wireValue(kv[1], fmt.Sprintf("%s[%q]", at, string(k)), secrets)
			if err != nil {
				return nil, err
			}
			m.Fields[string(k)] = e
		}
		return &pluginv1.Value{Kind: &pluginv1.Value_Map{Map: m}}, nil
	case *Record:
		m, err := wireRecord(x, at, secrets)
		return &pluginv1.Value{Kind: &pluginv1.Value_Map{Map: m}}, err
	}
	return nil, fmt.Errorf("%s: cannot send a %s to a plugin", at, v.Type())
}

// unwire converts a value from a plugin without validating it: the schema
// check (Type.Check) comes after, and refuses what is out of place. t, the
// type expected, tells records from maps in the paths of secrets; it may be
// nil for plain data. The secrets go back in their places, as secrets whose
// references start with from.
func unwire(t *Type, v *pluginv1.Value, at string, secrets map[string][]byte, from string, depth int) (starlark.Value, error) {
	if depth > maxDepth {
		return nil, fmt.Errorf("%s: value nested deeper than %d", at, maxDepth)
	}
	if t == nil {
		t = &Type{}
	}
	if t.kind == "optional" {
		t = t.elem
	}
	if s, ok := secrets[at]; ok && t.kind == "secret" {
		return &Secret{ref: secret.Ref{Backend: "op", Location: from + "." + at}, value: append([]byte{}, s...)}, nil
	}
	switch x := v.GetKind().(type) {
	case *pluginv1.Value_Bool:
		return starlark.Bool(x.Bool), nil
	case *pluginv1.Value_Int:
		return starlark.MakeInt64(x.Int), nil
	case *pluginv1.Value_Float:
		return starlark.Float(x.Float), nil
	case *pluginv1.Value_String_:
		return starlark.String(x.String_), nil
	case *pluginv1.Value_Bytes:
		return starlark.Bytes(x.Bytes), nil
	case *pluginv1.Value_List:
		items := make([]starlark.Value, len(x.List.GetItems()))
		for i, e := range x.List.GetItems() {
			ev, err := unwire(t.elem, e, fmt.Sprintf("%s[%d]", at, i), secrets, from, depth+1)
			if err != nil {
				return nil, err
			}
			items[i] = ev
		}
		return starlark.NewList(items), nil
	case *pluginv1.Value_Map:
		d := starlark.NewDict(len(x.Map.GetFields()))
		for _, k := range slices.Sorted(maps.Keys(x.Map.GetFields())) {
			et, path := t.elem, fmt.Sprintf("%s[%q]", at, k)
			if t.kind == "record" {
				et, path = t.record.types[k], within(at, k)
			}
			ev, err := unwire(et, x.Map.GetFields()[k], path, secrets, from, depth+1)
			if err != nil {
				return nil, err
			}
			if err := d.SetKey(starlark.String(k), ev); err != nil {
				return nil, err
			}
		}
		return d, nil
	}
	return starlark.None, nil
}

// unwireRecord converts and validates the output of an operation.
func unwireRecord(rt *RecordType, m *pluginv1.Map, secrets map[string][]byte) (*Record, error) {
	t := &Type{kind: "record", record: rt}
	v, err := unwire(t, &pluginv1.Value{Kind: &pluginv1.Value_Map{Map: m}}, "", secrets, rt.name, 0)
	if err != nil {
		return nil, err
	}
	given, _ := fieldsOf(v)
	return rt.build(given, rt.name)
}

// PlainMap converts variables from a fleet plugin into plain data.
func PlainMap(m *pluginv1.Map) (map[string]any, error) {
	v, err := unwire(nil, &pluginv1.Value{Kind: &pluginv1.Value_Map{Map: m}}, "", nil, "", 0)
	if err != nil {
		return nil, err
	}
	p, err := FromStarlark(v, RefuseSecrets)
	if err != nil {
		return nil, err
	}
	out, _ := p.(map[string]any)
	return out, nil
}

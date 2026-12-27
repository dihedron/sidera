package lang

import (
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
)

// Type is a schema type of spec §4: bool, int, float, string, bytes, secret,
// path, duration, list[T], map[string,T], optional[T], enum{a,b} or a record
// type.
type Type struct {
	kind   string // bool int float string bytes secret path duration list map optional enum record
	elem   *Type
	values []string
	record *RecordType
}

// ParseType reads a type string.
func ParseType(s string) (*Type, error) {
	p := &typeParser{s: s}
	t, err := p.parse(0)
	if err != nil {
		return nil, fmt.Errorf("type %q: %w", s, err)
	}
	if p.i != len(p.s) {
		return nil, fmt.Errorf("type %q: unexpected %q", s, p.s[p.i:])
	}
	return t, nil
}

type typeParser struct {
	s string
	i int
}

// skip goes past spaces.
func (p *typeParser) skip() {
	for p.i < len(p.s) && p.s[p.i] == ' ' {
		p.i++
	}
}

// word takes the next word: the name of a type or a value of an enum. It is
// "" if there is none.
func (p *typeParser) word() string {
	p.skip()
	start := p.i
	for p.i < len(p.s) {
		c := p.s[p.i]
		if c == '_' || c == '-' || c == '.' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
			p.i++
			continue
		}
		break
	}
	return p.s[start:p.i]
}

// expect goes past the character c, or says where it is missing.
func (p *typeParser) expect(c byte) error {
	p.skip()
	if p.i >= len(p.s) || p.s[p.i] != c {
		return fmt.Errorf("expected %q at column %d", c, p.i+1)
	}
	p.i++
	return nil
}

// parse reads one type, with the types inside it. The depth is limited, as
// the text may come from a plugin or from a course.
func (p *typeParser) parse(depth int) (*Type, error) {
	if depth > 16 {
		return nil, fmt.Errorf("nested too deep")
	}
	w := p.word()
	switch w {
	case "bool", "int", "float", "string", "bytes", "secret", "path", "duration":
		return &Type{kind: w}, nil
	case "list", "optional":
		if err := p.expect('['); err != nil {
			return nil, err
		}
		e, err := p.parse(depth + 1)
		if err != nil {
			return nil, err
		}
		if w == "optional" && e.kind == "optional" {
			return nil, fmt.Errorf("optional[optional[...]] says nothing more than optional[...]")
		}
		return &Type{kind: w, elem: e}, p.expect(']')
	case "map":
		if err := p.expect('['); err != nil {
			return nil, err
		}
		if k := p.word(); k != "string" {
			return nil, fmt.Errorf("map keys are strings: map[string,T]")
		}
		if err := p.expect(','); err != nil {
			return nil, err
		}
		e, err := p.parse(depth + 1)
		if err != nil {
			return nil, err
		}
		return &Type{kind: "map", elem: e}, p.expect(']')
	case "enum":
		if err := p.expect('{'); err != nil {
			return nil, err
		}
		t := &Type{kind: "enum"}
		for {
			v := p.word()
			if v == "" {
				return nil, fmt.Errorf("enum value expected at column %d", p.i+1)
			}
			if slices.Contains(t.values, v) {
				return nil, fmt.Errorf("enum value %q repeated", v)
			}
			t.values = append(t.values, v)
			p.skip()
			if p.i < len(p.s) && p.s[p.i] == ',' {
				p.i++
				continue
			}
			return t, p.expect('}')
		}
	case "":
		return nil, fmt.Errorf("type expected at column %d", p.i+1)
	default:
		return nil, fmt.Errorf("unknown type %q", w)
	}
}

// String writes the type as ParseType reads it; a record by its name.
func (t *Type) String() string {
	switch t.kind {
	case "list", "optional":
		return t.kind + "[" + t.elem.String() + "]"
	case "map":
		return "map[string," + t.elem.String() + "]"
	case "enum":
		return "enum{" + strings.Join(t.values, ",") + "}"
	case "record":
		return t.record.name
	}
	return t.kind
}

// Check validates v against t and returns it, coerced (int to float,
// durations and paths normalised) and frozen. at is the field path for
// errors.
func (t *Type) Check(v starlark.Value, at string) (starlark.Value, error) {
	wrong := func() error { return fmt.Errorf("%s: want %s, got %s", at, t, v.Type()) }
	// in check mode, an Unknown stands for a value of any type; the call that
	// gets it is reported, not sent (.specs/sidera-simulate.md §2)
	if _, ok := v.(*unknownVal); ok {
		return v, nil
	}
	if s, ok := v.(starlark.String); ok && strings.Contains(string(s), markerOpen) && t.kind != "string" && t.kind != "optional" {
		return v, nil
	}
	switch t.kind {
	case "optional":
		if v == starlark.None {
			return v, nil
		}
		return t.elem.Check(v, at)
	case "bool":
		if _, ok := v.(starlark.Bool); ok {
			return v, nil
		}
	case "int":
		if _, ok := v.(starlark.Int); ok {
			return v, nil
		}
	case "float":
		switch x := v.(type) {
		case starlark.Float:
			return v, nil
		case starlark.Int:
			return x.Float(), nil
		}
	case "string":
		if _, ok := v.(starlark.String); ok {
			return v, nil
		}
	case "bytes":
		if _, ok := v.(starlark.Bytes); ok {
			return v, nil
		}
	case "secret":
		if _, ok := v.(*Secret); ok {
			return v, nil
		}
	case "path":
		if s, ok := v.(starlark.String); ok {
			if s == "" || strings.ContainsRune(string(s), 0) {
				return nil, fmt.Errorf("%s: invalid path %q", at, string(s))
			}
			return starlark.String(path.Clean(string(s))), nil
		}
	case "duration":
		if s, ok := v.(starlark.String); ok {
			d, err := ParseDuration(string(s))
			if err != nil {
				return nil, fmt.Errorf("%s: %w", at, err)
			}
			return starlark.String(d.String()), nil
		}
	case "enum":
		if s, ok := v.(starlark.String); ok {
			if !slices.Contains(t.values, string(s)) {
				return nil, fmt.Errorf("%s: %q is not one of %s", at, string(s), strings.Join(t.values, ", "))
			}
			return v, nil
		}
	case "list":
		l, ok := v.(starlark.Indexable)
		if _, isStr := v.(starlark.String); !ok || isStr {
			break
		}
		if _, isSet := v.(*HostSet); isSet {
			break
		}
		out := make([]starlark.Value, l.Len())
		for i := range out {
			e, err := t.elem.Check(l.Index(i), fmt.Sprintf("%s[%d]", at, i))
			if err != nil {
				return nil, err
			}
			out[i] = e
		}
		r := starlark.NewList(out)
		r.Freeze()
		return r, nil
	case "map":
		d, ok := v.(*starlark.Dict)
		if !ok {
			break
		}
		out := starlark.NewDict(d.Len())
		for _, kv := range d.Items() {
			k, ok := kv[0].(starlark.String)
			if !ok {
				return nil, fmt.Errorf("%s: key %s is not a string", at, kv[0])
			}
			e, err := t.elem.Check(kv[1], fmt.Sprintf("%s[%q]", at, string(k)))
			if err != nil {
				return nil, err
			}
			_ = out.SetKey(k, e) // a fresh dict with string keys
		}
		out.Freeze()
		return out, nil
	case "record":
		if r, ok := v.(*Record); ok && r.typ == t.record {
			return v, nil
		}
		if given, ok := fieldsOf(v); ok && t.record.wire {
			return t.record.build(given, at)
		}
		if r, ok := v.(*Record); ok {
			return nil, fmt.Errorf("%s: want %s, got %s", at, t.record.name, r.typ.name)
		}
	}
	return nil, wrong()
}

// ParseDuration reads a duration such as "30s", "5m" or "1h30m": Go's
// syntax, positive, at most 30 days.
func ParseDuration(s string) (time.Duration, error) {
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("invalid duration %q (for example 30s, 5m, 1h30m)", s)
	}
	if d <= 0 || d > 30*24*time.Hour {
		return 0, fmt.Errorf("duration %q out of range (above 0, at most 720h)", s)
	}
	return d, nil
}

// RecordType is a record type made by record(): a name and typed fields.
// Calling it builds a Record and validates every field.
type RecordType struct {
	name   string
	fields []string
	types  map[string]*Type
	// Record types of plugin manifests also have defaults, and take a dict,
	// a struct or any record with the right fields: a program has no way to
	// name them.
	wire     bool
	defaults map[string]starlark.Value
}

var _ starlark.Callable = (*RecordType)(nil)

func (rt *RecordType) String() string        { return "record_type(" + rt.name + ")" }
func (rt *RecordType) Type() string          { return "record_type" }
func (rt *RecordType) Name() string          { return rt.name }
func (rt *RecordType) Freeze()               {}
func (rt *RecordType) Truth() starlark.Bool  { return true }
func (rt *RecordType) Hash() (uint32, error) { return starlark.String(rt.name).Hash() }

// CallInternal builds a record from keyword arguments only.
func (rt *RecordType) CallInternal(_ *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if len(args) > 0 {
		return nil, fmt.Errorf("%s: fields are given by name", rt.name)
	}
	given := map[string]starlark.Value{}
	for _, kv := range kwargs {
		given[string(kv[0].(starlark.String))] = kv[1]
	}
	return rt.build(given, rt.name)
}

// build makes a record; at is its path in errors.
func (rt *RecordType) build(given map[string]starlark.Value, at string) (*Record, error) {
	var unknown []string
	for k := range given {
		if _, ok := rt.types[k]; !ok {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)
		return nil, fmt.Errorf("%s: unknown field %s (fields: %s)", at, strings.Join(unknown, ", "), strings.Join(rt.fields, ", "))
	}
	r := &Record{typ: rt, values: make(map[string]starlark.Value, len(rt.fields))}
	for _, f := range rt.fields {
		t := rt.types[f]
		v, ok := given[f]
		if !ok {
			v, ok = rt.defaults[f]
		}
		if !ok {
			if t.kind != "optional" {
				return nil, fmt.Errorf("%s: missing field %s", at, f)
			}
			v = starlark.None
		}
		cv, err := t.Check(v, at+"."+f)
		if err != nil {
			return nil, err
		}
		cv.Freeze()
		r.values[f] = cv
	}
	return r, nil
}

// Record is a value of a RecordType; frozen.
type Record struct {
	typ    *RecordType
	values map[string]starlark.Value
}

var (
	_ starlark.HasAttrs   = (*Record)(nil)
	_ starlark.Comparable = (*Record)(nil)
)

// String writes the record as a call that would make it. Secrets show
// themselves as such, never their value.
func (r *Record) String() string {
	var b strings.Builder
	b.WriteString(r.typ.name + "(")
	for i, f := range r.typ.fields {
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(&b, "%s = %s", f, r.values[f])
	}
	return b.String() + ")"
}

func (r *Record) Type() string                          { return r.typ.name }
func (r *Record) Freeze()                               {}
func (r *Record) Truth() starlark.Bool                  { return true }
func (r *Record) Hash() (uint32, error)                 { return 0, fmt.Errorf("a %s cannot be hashed", r.typ.name) }
func (r *Record) Attr(n string) (starlark.Value, error) { return r.values[n], nil }
func (r *Record) AttrNames() []string                   { return slices.Sorted(slices.Values(r.typ.fields)) }

// CompareSameType says whether two records are equal: of the same type, with
// equal fields. Records have no order.
func (r *Record) CompareSameType(op syntax.Token, y starlark.Value, depth int) (bool, error) {
	o := y.(*Record)
	if op != syntax.EQL && op != syntax.NEQ {
		return false, fmt.Errorf("%s values cannot be ordered", r.typ.name)
	}
	eq := r.typ == o.typ
	for _, f := range r.typ.fields {
		if !eq {
			break
		}
		e, err := starlark.EqualDepth(r.values[f], o.values[f], depth-1)
		if err != nil {
			return false, err
		}
		eq = e
	}
	return eq == (op == syntax.EQL), nil
}

// builtinRecord is record(name, **fields): fields are type strings or
// record types.
func builtinRecord(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var name string
	if err := starlark.UnpackPositionalArgs(b.Name(), args, nil, 1, &name); err != nil {
		return nil, err
	}
	if !identifier(name) {
		return nil, fmt.Errorf("record: invalid name %q", name)
	}
	if len(kwargs) == 0 {
		return nil, fmt.Errorf("record %s: no fields", name)
	}
	rt := &RecordType{name: name, types: map[string]*Type{}}
	for _, kv := range kwargs {
		f := string(kv[0].(starlark.String))
		var t *Type
		switch x := kv[1].(type) {
		case starlark.String:
			var err error
			if t, err = ParseType(string(x)); err != nil {
				return nil, fmt.Errorf("record %s: field %s: %w", name, f, err)
			}
		case *RecordType:
			t = &Type{kind: "record", record: x}
		default:
			return nil, fmt.Errorf("record %s: field %s: want a type string or a record type, got %s", name, f, kv[1].Type())
		}
		rt.fields = append(rt.fields, f)
		rt.types[f] = t
	}
	return rt, nil
}

// identifier says whether s is a name in Starlark, reserved words aside.
func identifier(s string) bool {
	if s == "" {
		return false
	}
	for i, c := range s {
		if c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || i > 0 && c >= '0' && c <= '9' {
			continue
		}
		return false
	}
	return true
}

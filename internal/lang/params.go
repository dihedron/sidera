package lang

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"

	"github.com/dihedron/sidera/internal/secret"
)

// Param is one declared parameter: param.string(...) and friends.
type Param struct {
	typ *Type
	def starlark.Value // nil: required
	doc string
}

func (p *Param) String() string        { return "param(" + p.typ.String() + ")" }
func (p *Param) Type() string          { return "param" }
func (p *Param) Freeze()               {}
func (p *Param) Truth() starlark.Bool  { return true }
func (p *Param) Hash() (uint32, error) { return 0, errors.New("a param cannot be hashed") }

// Params is the value of PARAMS: the parameters of a course, by name.
type Params struct {
	names  []string
	params map[string]*Param
}

func (p *Params) String() string        { return "params(" + strings.Join(p.names, ", ") + ")" }
func (p *Params) Type() string          { return "params" }
func (p *Params) Freeze()               {}
func (p *Params) Truth() starlark.Bool  { return true }
func (p *Params) Hash() (uint32, error) { return 0, errors.New("params cannot be hashed") }

// ParamInfo is what a parameter says of itself.
type ParamInfo struct {
	Name, Type, Doc string
	Values          []string // those of an enum
	Required        bool
	Default         string // as Starlark writes it
	Plain           any    // the default as plain data; of a secret, its reference
}

// Describe lists the parameters.
func (p *Params) Describe() []ParamInfo {
	var out []ParamInfo
	for _, n := range p.names {
		q := p.params[n]
		d := ParamInfo{Name: n, Type: q.typ.String(), Doc: q.doc, Values: q.typ.values, Required: q.def == nil}
		if q.def != nil {
			d.Default, d.Plain = q.def.String(), Plain(q.def)
			if s, ok := q.def.(*Secret); ok {
				d.Plain = s.ref.String()
			}
		}
		out = append(out, d)
	}
	return out
}

// Bind validates command-line values (-p name=value) against the
// declaration and returns the frozen ctx.params struct. Unknown names and
// missing required parameters are errors.
func (p *Params) Bind(given map[string]string) (*starlarkstruct.Struct, error) {
	if p == nil {
		p = &Params{params: map[string]*Param{}}
	}
	var errs []error
	keys := make([]string, 0, len(given))
	for k := range given {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if _, ok := p.params[k]; !ok {
			known := "none are declared"
			if len(p.names) > 0 {
				known = "known: " + strings.Join(p.names, ", ")
			}
			errs = append(errs, fmt.Errorf("unknown parameter %q (%s)", k, known))
		}
	}
	values := starlark.StringDict{}
	for _, n := range p.names {
		q := p.params[n]
		raw, ok := given[n]
		if !ok {
			if q.def == nil {
				errs = append(errs, fmt.Errorf("parameter %s is required (%s)", n, q.typ))
				continue
			}
			values[n] = q.def
			continue
		}
		v, err := parseParam(q.typ, raw)
		if err != nil {
			errs = append(errs, fmt.Errorf("parameter %s: %w", n, err))
			continue
		}
		if v, err = q.typ.Check(v, "parameter "+n); err != nil {
			errs = append(errs, err)
			continue
		}
		values[n] = v
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	s := starlarkstruct.FromStringDict(starlark.String("params"), values)
	s.Freeze()
	return s, nil
}

// parseParam reads a command-line value as type t: lists and maps as JSON,
// secrets as references, everything else as written.
func parseParam(t *Type, raw string) (starlark.Value, error) {
	switch t.kind {
	case "optional":
		if raw == "" {
			return starlark.None, nil
		}
		return parseParam(t.elem, raw)
	case "bool":
		switch raw {
		case "true":
			return starlark.True, nil
		case "false":
			return starlark.False, nil
		}
		return nil, fmt.Errorf("want true or false, got %q", raw)
	case "int":
		i, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("want an integer, got %q", raw)
		}
		return starlark.MakeInt64(i), nil
	case "float":
		f, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return nil, fmt.Errorf("want a number, got %q", raw)
		}
		return starlark.Float(f), nil
	case "secret":
		r, err := secret.Parse(raw)
		if err != nil {
			return nil, err
		}
		return &Secret{ref: r}, nil
	case "list", "map":
		var v any
		if err := json.Unmarshal([]byte(raw), &v); err != nil {
			return nil, fmt.Errorf("want JSON for %s: %w", t, err)
		}
		return ToStarlark(jsonNumbers(v))
	default: // string, bytes, path, duration, enum
		if t.kind == "bytes" {
			return starlark.Bytes(raw), nil
		}
		return starlark.String(raw), nil
	}
}

// jsonNumbers turns float64 values without a fraction into int64.
func jsonNumbers(v any) any {
	switch x := v.(type) {
	case float64:
		if x == float64(int64(x)) {
			return int64(x)
		}
		return x
	case []any:
		for i := range x {
			x[i] = jsonNumbers(x[i])
		}
	case map[string]any:
		for k := range x {
			x[k] = jsonNumbers(x[k])
		}
	}
	return v
}

// paramModule is the param namespace: param.string(default=, enum=, doc=),
// param.int, param.float, param.bool, param.duration, param.path,
// param.secret and param.list(of=, ...).
func paramModule() *starlarkstruct.Module {
	members := starlark.StringDict{}
	for _, kind := range []string{"string", "int", "float", "bool", "duration", "path", "secret", "list"} {
		members[kind] = starlark.NewBuiltin("param."+kind, func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			var (
				def  starlark.Value
				enum *starlark.List
				of   = "string"
				doc  string
			)
			pairs := []any{"default?", &def, "doc?", &doc}
			switch kind {
			case "string":
				pairs = append(pairs, "enum?", &enum)
			case "list":
				pairs = append(pairs, "of?", &of)
			}
			if err := starlark.UnpackArgs(b.Name(), args, kwargs, pairs...); err != nil {
				return nil, err
			}
			spec := kind
			switch {
			case kind == "list":
				spec = "list[" + of + "]"
			case enum != nil:
				var vs []string
				for i := range enum.Len() {
					s, ok := enum.Index(i).(starlark.String)
					if !ok || !identifierish(string(s)) {
						return nil, fmt.Errorf("%s: enum values are simple strings, got %s", b.Name(), enum.Index(i))
					}
					vs = append(vs, string(s))
				}
				spec = "enum{" + strings.Join(vs, ",") + "}"
			}
			t, err := ParseType(spec)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", b.Name(), err)
			}
			p := &Param{typ: t, doc: doc}
			if def != nil {
				if kind == "secret" {
					if s, ok := def.(starlark.String); ok {
						r, err := secret.Parse(string(s))
						if err != nil {
							return nil, fmt.Errorf("%s: default: %w", b.Name(), err)
						}
						def = &Secret{ref: r}
					}
				}
				v, err := t.Check(def, "default")
				if err != nil {
					return nil, fmt.Errorf("%s: %w", b.Name(), err)
				}
				v.Freeze()
				p.def = v
			}
			return p, nil
		})
	}
	return &starlarkstruct.Module{Name: "param", Members: members}
}

// identifierish says whether s is made of letters, digits and _ - . only.
func identifierish(s string) bool {
	if s == "" {
		return false
	}
	return !slices.ContainsFunc([]rune(s), func(c rune) bool {
		return c != '_' && c != '-' && c != '.' && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9')
	})
}

// builtinParams is params(**declarations).
func builtinParams(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if len(args) > 0 {
		return nil, fmt.Errorf("%s: parameters are declared by name", b.Name())
	}
	p := &Params{params: map[string]*Param{}}
	for _, kv := range kwargs {
		n := string(kv[0].(starlark.String))
		q, ok := kv[1].(*Param)
		if !ok {
			return nil, fmt.Errorf("%s: %s: want param.<type>(...), got %s", b.Name(), n, kv[1].Type())
		}
		p.names = append(p.names, n)
		p.params[n] = q
	}
	return p, nil
}

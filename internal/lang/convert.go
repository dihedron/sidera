package lang

import (
	"fmt"
	"math"
	"slices"
	"sort"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"

	"github.com/dihedron/sidera/internal/secret"
)

// maxDepth bounds the nesting of converted values.
const maxDepth = 64

// ToStarlark converts plain Go data (fleet vars, decoded documents) into
// frozen Starlark values. Maps become dicts with sorted keys, so the result
// does not depend on Go's map order.
func ToStarlark(v any) (starlark.Value, error) { return toStarlark(v, 0) }

// toStarlark does the work of ToStarlark; depth counts the lists and maps
// around v. Lists and dicts come out frozen, and dicts with their keys in
// order, so that a course sees the same thing at each run.
func toStarlark(v any, depth int) (starlark.Value, error) {
	if depth > maxDepth {
		return nil, fmt.Errorf("value nested deeper than %d", maxDepth)
	}
	switch x := v.(type) {
	case nil:
		return starlark.None, nil
	case bool:
		return starlark.Bool(x), nil
	case int:
		return starlark.MakeInt(x), nil
	case int64:
		return starlark.MakeInt64(x), nil
	case uint64:
		return starlark.MakeUint64(x), nil
	case float64:
		return starlark.Float(x), nil
	case string:
		return starlark.String(x), nil
	case []byte:
		return starlark.Bytes(x), nil
	case secret.Ref:
		return &Secret{ref: x}, nil
	case []any:
		elems := make([]starlark.Value, len(x))
		for i, e := range x {
			sv, err := toStarlark(e, depth+1)
			if err != nil {
				return nil, err
			}
			elems[i] = sv
		}
		l := starlark.NewList(elems)
		l.Freeze()
		return l, nil
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		d := starlark.NewDict(len(x))
		for _, k := range keys {
			sv, err := toStarlark(x[k], depth+1)
			if err != nil {
				return nil, err
			}
			if err := d.SetKey(starlark.String(k), sv); err != nil {
				return nil, err
			}
		}
		d.Freeze()
		return d, nil
	case starlark.Value:
		return x, nil
	default:
		return nil, fmt.Errorf("cannot convert a value of type %T", v)
	}
}

// Secrets says what FromStarlark does with a Secret.
type Secrets int

const (
	// RefuseSecrets makes a Secret an error (templates, JSON, attributes).
	RefuseSecrets Secrets = iota
	// KeepSecrets returns its secret.Ref (host variables).
	KeepSecrets
	// MaskSecrets returns the string "<secret>" (events).
	MaskSecrets
	// HoldSecrets returns the *Secret itself (template data).
	HoldSecrets
)

// FromStarlark converts a Starlark value into plain Go data: nil, bool,
// int64, float64, string, []any, map[string]any (and secret.Ref with
// KeepSecrets). Structs and records become maps.
func FromStarlark(v starlark.Value, s Secrets) (any, error) { return fromStarlark(v, s, 0) }

// fromStarlark does the work of FromStarlark; s says what becomes of a
// secret, and depth counts the containers around v. An error says where in
// the value it is, as in [2].name.
func fromStarlark(v starlark.Value, s Secrets, depth int) (any, error) {
	if depth > maxDepth {
		return nil, fmt.Errorf("value nested deeper than %d", maxDepth)
	}
	switch x := v.(type) {
	case starlark.NoneType:
		return nil, nil
	case starlark.Bool:
		return bool(x), nil
	case starlark.Int:
		i, ok := x.Int64()
		if !ok {
			return nil, fmt.Errorf("integer %s out of range", x)
		}
		return i, nil
	case starlark.Float:
		f := float64(x)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, fmt.Errorf("float %s has no plain value", x)
		}
		return f, nil
	case starlark.String:
		return string(x), nil
	case starlark.Bytes:
		return string(x), nil
	case *unknownVal:
		// the marker: a template renders it into its text; events describe
		// it (runtime.describe)
		return x.String(), nil
	case *Secret:
		switch s {
		case KeepSecrets:
			if x.value != nil || x.tmpl != nil {
				return nil, fmt.Errorf("a secret made by an operation or a template cannot be kept here")
			}
			return x.ref, nil
		case HoldSecrets:
			return x, nil
		case MaskSecrets:
			return "<secret>", nil
		default:
			return nil, fmt.Errorf("a secret cannot be used here")
		}
	case *starlark.List, starlark.Tuple:
		seq := x.(starlark.Indexable)
		out := make([]any, seq.Len())
		for i := range out {
			e, err := fromStarlark(seq.Index(i), s, depth+1)
			if err != nil {
				return nil, fmt.Errorf("[%d]: %w", i, err)
			}
			out[i] = e
		}
		return out, nil
	case *starlark.Dict:
		out := make(map[string]any, x.Len())
		for _, item := range x.Items() {
			k, ok := item[0].(starlark.String)
			if !ok {
				return nil, fmt.Errorf("dict key %s is not a string", item[0])
			}
			e, err := fromStarlark(item[1], s, depth+1)
			if err != nil {
				return nil, fmt.Errorf("[%q]: %w", string(k), err)
			}
			out[string(k)] = e
		}
		return out, nil
	case starlark.HasAttrs:
		if _, ok := x.(*starlarkstruct.Struct); !ok {
			if _, ok := x.(*Record); !ok {
				break
			}
		}
		names := slices.Clone(x.AttrNames())
		out := make(map[string]any, len(names))
		for _, n := range names {
			av, err := x.Attr(n)
			if err != nil {
				return nil, err
			}
			e, err := fromStarlark(av, s, depth+1)
			if err != nil {
				return nil, fmt.Errorf(".%s: %w", n, err)
			}
			out[n] = e
		}
		return out, nil
	}
	return nil, fmt.Errorf("cannot use a value of type %s here", v.Type())
}

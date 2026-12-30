package lang

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"unicode/utf8"

	"go.starlark.net/starlark"
	yaml "go.yaml.in/yaml/v3"

	"github.com/dihedron/sidera/internal/secret"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

// MaxSettingsSize caps a settings file.
const MaxSettingsSize = 1 << 20

// ParseSettings reads a YAML settings file strictly (spec §13): one
// document, a mapping, without anchors, aliases, tags or repeated keys. An
// empty file gives nil. Errors name the file and the line.
func ParseSettings(file string, src []byte) (*yaml.Node, error) {
	if len(src) > MaxSettingsSize {
		return nil, fmt.Errorf("%s: larger than %d bytes", file, MaxSettingsSize)
	}
	if !utf8.Valid(src) {
		return nil, fmt.Errorf("%s: not valid UTF-8", file)
	}
	dec := yaml.NewDecoder(bytes.NewReader(src))
	var doc, extra yaml.Node
	if err := dec.Decode(&doc); errors.Is(err, io.EOF) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s: more than one document", file)
	}
	n := doc.Content[0]
	if empty(n) {
		return nil, nil
	}
	if n.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s:%d: want settings, as \"name: value\"", file, n.Line)
	}
	return n, plainNode(n, file, 0)
}

// CheckSettings refuses, in a node of a YAML file that something else has read,
// the parts of YAML that ParseSettings refuses.
func CheckSettings(n *yaml.Node, file string) error { return plainNode(n, file, 0) }

// empty is a setting without a value.
func empty(n *yaml.Node) bool { return n.Kind == yaml.ScalarNode && n.Style == 0 && n.Value == "" }

// plainNode refuses, in n and all that is below it, the parts of YAML that a
// settings file does without: anchors, aliases, tags, names that are not
// plain strings and names that are set twice.
func plainNode(n *yaml.Node, file string, depth int) error {
	fail := func(n *yaml.Node, what string) error { return fmt.Errorf("%s:%d: %s", file, n.Line, what) }
	switch {
	case depth > maxDepth:
		return fail(n, "nested too deep")
	case n.Anchor != "" || n.Kind == yaml.AliasNode:
		return fail(n, "anchors and aliases are not allowed")
	case n.Style&yaml.TaggedStyle != 0:
		return fail(n, "tags are not allowed")
	}
	if n.Kind == yaml.MappingNode {
		seen := map[string]bool{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Kind != yaml.ScalarNode {
				return fail(k, "a name must be a plain string")
			}
			if seen[k.Value] {
				return fail(k, fmt.Sprintf("%s is set twice", k.Value))
			}
			seen[k.Value] = true
		}
	}
	for _, c := range n.Content {
		if err := plainNode(c, file, depth+1); err != nil {
			return err
		}
	}
	return nil
}

// Settings reads the settings of a schema from a node of ParseSettings, nil
// for none, and completes them with the defaults. A value has the type its
// schema says, whatever it looks like. Secrets are returned apart, by field
// path, as references. what is the path of the settings in errors.
func Settings(s *pluginv1.Schema, n *yaml.Node, file, what string) (*pluginv1.Map, map[string]secret.Ref, error) {
	rt, err := schemaFrom(s, what, false, 0)
	if err != nil {
		return nil, nil, err
	}
	d := settings{file: file}
	given := map[string]starlark.Value{}
	if n != nil && !empty(n) {
		if given, err = d.fields(rt, n, what); err != nil {
			return nil, nil, err
		}
	}
	r, err := rt.build(given, what)
	if err != nil {
		if n != nil {
			err = d.fail(n, "%w", err)
		}
		return nil, nil, err
	}
	found := map[string]*Secret{}
	m, err := wireRecord(r, "", found)
	if err != nil {
		return nil, nil, err
	}
	refs := map[string]secret.Ref{}
	for at, v := range found {
		refs[at] = v.ref
	}
	return m, refs, nil
}

type settings struct{ file string }

func (d settings) fail(n *yaml.Node, format string, args ...any) error {
	return fmt.Errorf("%s:%d: %w", d.file, n.Line, fmt.Errorf(format, args...))
}

// fields reads a mapping as the fields of the record rt. A name that the
// record does not have is an error, which suggests a similar one. Fields
// that are missing are left to the one who builds the record.
func (d settings) fields(rt *RecordType, n *yaml.Node, at string) (map[string]starlark.Value, error) {
	if n.Kind != yaml.MappingNode {
		return nil, d.fail(n, "%s: want settings, as \"name: value\"", at)
	}
	out := map[string]starlark.Value{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		t := rt.types[k.Value]
		if t == nil {
			return nil, d.fail(k, "%s", Unknown(within(at, k.Value), k.Value, rt.fields))
		}
		sv, err := d.value(t, v, within(at, k.Value))
		if err != nil {
			return nil, err
		}
		out[k.Value] = sv
	}
	return out, nil
}

// value reads a node as a t; the checks of Type.Check that name no line are
// made here as well, so that the error has one.
func (d settings) value(t *Type, n *yaml.Node, at string) (starlark.Value, error) {
	v, err := d.convert(t, n, at)
	if err != nil {
		return nil, err
	}
	if v, err = t.Check(v, at); err != nil {
		return nil, d.fail(n, "%w", err)
	}
	return v, nil
}

// convert reads the node as a value of type t; at is its place in the file,
// for the errors. The type decides, not what YAML would guess: 1.10 is the
// string "1.10" where a string is wanted. A secret must be a reference, and
// an error about one does not show what was written.
func (d settings) convert(t *Type, n *yaml.Node, at string) (starlark.Value, error) {
	switch t.kind {
	case "optional":
		return d.convert(t.elem, n, at)
	case "list":
		if n.Kind != yaml.SequenceNode {
			return nil, d.fail(n, "%s: want a list", at)
		}
		out := make([]starlark.Value, len(n.Content))
		for i, c := range n.Content {
			v, err := d.value(t.elem, c, fmt.Sprintf("%s[%d]", at, i))
			if err != nil {
				return nil, err
			}
			out[i] = v
		}
		return starlark.NewList(out), nil
	case "map":
		if n.Kind != yaml.MappingNode {
			return nil, d.fail(n, "%s: want a mapping", at)
		}
		out := starlark.NewDict(len(n.Content) / 2)
		for i := 0; i+1 < len(n.Content); i += 2 {
			v, err := d.value(t.elem, n.Content[i+1], fmt.Sprintf("%s[%q]", at, n.Content[i].Value))
			if err != nil {
				return nil, err
			}
			_ = out.SetKey(starlark.String(n.Content[i].Value), v) // a fresh dict with string keys
		}
		return out, nil
	case "record":
		given, err := d.fields(t.record, n, at)
		if err != nil {
			return nil, err
		}
		r, err := t.record.build(given, at)
		if err != nil {
			return nil, d.fail(n, "%w", err)
		}
		return r, nil
	}
	if n.Kind != yaml.ScalarNode {
		return nil, d.fail(n, "%s: want %s", at, t)
	}
	if empty(n) {
		return nil, d.fail(n, "%s: it has no value", at)
	}
	s := n.Value
	switch t.kind {
	case "bool":
		if s == "true" || s == "false" {
			return starlark.Bool(s == "true"), nil
		}
		return nil, d.fail(n, "%s: want true or false, not %q", at, s)
	case "int":
		i, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return nil, d.fail(n, "%s: want an integer, not %q", at, s)
		}
		return starlark.MakeInt64(i), nil
	case "float":
		f, err := strconv.ParseFloat(s, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, d.fail(n, "%s: want a number, not %q", at, s)
		}
		return starlark.Float(f), nil
	case "bytes":
		return starlark.Bytes(s), nil
	case "secret":
		r, err := secret.Parse(s)
		if err != nil {
			// the value is not shown: it may be the secret itself
			return nil, d.fail(n, "%s: want a reference to a secret, such as env:NAME or file:PATH, never its value", at)
		}
		return &Secret{ref: r}, nil
	}
	return starlark.String(s), nil
}

// Unknown says that a name is none of those known, with the nearest.
func Unknown(what, name string, known []string) string {
	best, least := "", max(2, len(name)/3)+1
	for _, k := range slices.Sorted(slices.Values(known)) {
		if n := edits(name, k); n < least {
			best, least = k, n
		}
	}
	if best != "" {
		return fmt.Sprintf("%s: unknown setting; did you mean %s?", what, best)
	}
	return what + ": unknown setting"
}

// edits is the Levenshtein distance of two short names.
func edits(a, b string) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i := range len(a) {
		diag := row[0]
		row[0] = i + 1
		for j := range len(b) {
			cost := 1
			if a[i] == b[j] {
				cost = 0
			}
			diag, row[j+1] = row[j+1], min(row[j+1]+1, row[j]+1, diag+cost)
		}
	}
	return row[len(b)]
}

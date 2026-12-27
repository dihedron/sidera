package lang

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
	"go.starlark.net/syntax"

	"github.com/dihedron/sidera/internal/fleet"
)

// unknownVal is an Unknown: a value that exists only after a change, in check mode
// (.specs/sidera-simulate.md §3): an output field marked known_after_apply,
// or an output of an operation that was not run. It flows through the
// program; an operation called with one is reported, not sent.
type unknownVal struct {
	r      *runtime
	id     int
	origin string // such as lxd.instance(vm1).out.address
}

var (
	_ starlark.HasAttrs   = (*unknownVal)(nil)
	_ starlark.HasBinary  = (*unknownVal)(nil)
	_ starlark.Mapping    = (*unknownVal)(nil)
	_ starlark.Container  = (*unknownVal)(nil)
	_ starlark.Sequence   = (*unknownVal)(nil)
	_ starlark.Callable   = (*unknownVal)(nil)
	_ starlark.Comparable = (*unknownVal)(nil)
)

// markerOpen starts every marker: ⟨unknown:TOKEN:ID⟩.
const markerOpen = "⟨unknown:"

// String is the marker: Starlark formats strings without asking the values,
// so a string made from an Unknown carries it (§3.2).
func (u *unknownVal) String() string {
	return markerOpen + u.r.token + ":" + strconv.Itoa(u.id) + "⟩"
}
func (u *unknownVal) Type() string          { return "unknown" }
func (u *unknownVal) Freeze()               {}
func (u *unknownVal) Name() string          { return "unknown" }
func (u *unknownVal) Hash() (uint32, error) { return 0, u.refuse("used as a key") }

// Truth, Len and Iterate cannot fail in Starlark: they record the trap and
// give a neutral answer; the run stops at its next operation (§9, Q1).
func (u *unknownVal) Truth() starlark.Bool       { u.r.trap(u.origin); return false }
func (u *unknownVal) Len() int                   { u.r.trap(u.origin); return 0 }
func (u *unknownVal) Iterate() starlark.Iterator { u.r.trap(u.origin); return emptyIterator{} }

// Attributes, keys, calls and arithmetic give the same Unknown.
func (u *unknownVal) Attr(string) (starlark.Value, error) { return u, nil }
func (u *unknownVal) AttrNames() []string                 { return nil }
func (u *unknownVal) Get(starlark.Value) (starlark.Value, bool, error) {
	return u, true, nil
}
func (u *unknownVal) CallInternal(*starlark.Thread, starlark.Tuple, []starlark.Tuple) (starlark.Value, error) {
	return u, nil
}
func (u *unknownVal) Binary(syntax.Token, starlark.Value, starlark.Side) (starlark.Value, error) {
	return u, nil
}
func (u *unknownVal) Has(starlark.Value) (bool, error) { return false, u.refuse("searched with in") }
func (u *unknownVal) CompareSameType(syntax.Token, starlark.Value, int) (bool, error) {
	return false, u.refuse("compared")
}

func (u *unknownVal) refuse(what string) error {
	return fmt.Errorf("%s is unknown until apply and cannot be %s; test it with is_known()", u.origin, what)
}

type emptyIterator struct{}

func (emptyIterator) Next(*starlark.Value) bool { return false }
func (emptyIterator) Done()                     {}

// setMode is called once, before the run: in check mode, Unknowns carry a
// token of the run in their markers.
func (r *runtime) setMode(mode, runID string) {
	r.mode = mode
	sum := sha256.Sum256([]byte("unknown/" + runID))
	r.token = hex.EncodeToString(sum[:6])
}

func (r *runtime) checking() bool { return r.mode == "check" }

// unknown makes an Unknown of origin.
func (r *runtime) unknown(origin string) *unknownVal {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.origins = append(r.origins, origin)
	return &unknownVal{r: r, id: len(r.origins), origin: origin}
}

// trap records the first truth test, length or iteration of an Unknown.
func (r *runtime) trap(origin string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.trappedAt == "" {
		r.trappedAt = origin
	}
}

// trapped is where the first unknown value that a condition met comes from,
// or "".
func (r *runtime) trapped() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.trappedAt
}

// errTrapped is the error of an operation, or of the run's end, after a
// truth test on an Unknown: what follows cannot be predicted.
func (r *runtime) errTrapped(at string) error {
	origin := r.trapped()
	if origin == "" {
		return nil
	}
	return fmt.Errorf("cannot predict past %s: a truth test, len() or loop on %s, unknown until apply; test it with is_known()", at, origin)
}

// originOf reads a marker's ID: the origin, or "a forged marker" for one of
// another run or of no Unknown.
func (r *runtime) originOf(token, id string) string {
	n, err := strconv.Atoi(id)
	r.mu.Lock()
	defer r.mu.Unlock()
	if token != r.token || err != nil || n < 1 || n > len(r.origins) {
		return "a forged marker"
	}
	return r.origins[n-1]
}

// markers returns the token and ID of each marker in s, in order.
func markers(s string) [][2]string {
	var out [][2]string
	for {
		i := strings.Index(s, markerOpen)
		if i < 0 {
			return out
		}
		s = s[i+len(markerOpen):]
		j := strings.Index(s, "⟩")
		if j < 0 {
			return append(out, [2]string{"", ""})
		}
		token, id, _ := strings.Cut(s[:j], ":")
		out = append(out, [2]string{token, id})
		s = s[j+len("⟩"):]
	}
}

// unknownsIn returns the origins of the Unknowns in v, each once, in the
// order found: Unknowns, markers in strings, and what containers, records,
// structs, hosts and secret templates hold.
func (r *runtime) unknownsIn(v starlark.Value) []string {
	var out []string
	add := func(o string) {
		if !slices.Contains(out, o) {
			out = append(out, o)
		}
	}
	var walk func(v starlark.Value, depth int)
	var plain func(v any, depth int)
	text := func(s string) {
		for _, m := range markers(s) {
			add(r.originOf(m[0], m[1]))
		}
	}
	plain = func(v any, depth int) {
		if depth > maxDepth {
			return
		}
		switch x := v.(type) {
		case string:
			text(x)
		case []any:
			for _, e := range x {
				plain(e, depth+1)
			}
		case map[string]any:
			for k, e := range x {
				text(k)
				plain(e, depth+1)
			}
		case starlark.Value:
			walk(x, depth+1)
		}
	}
	walk = func(v starlark.Value, depth int) {
		if depth > maxDepth {
			return
		}
		switch x := v.(type) {
		case *unknownVal:
			add(x.origin)
		case starlark.String:
			text(string(x))
		case *starlark.List, starlark.Tuple:
			seq := x.(starlark.Indexable)
			for i := range seq.Len() {
				walk(seq.Index(i), depth+1)
			}
		case *starlark.Dict:
			for _, kv := range x.Items() {
				walk(kv[0], depth+1)
				walk(kv[1], depth+1)
			}
		case *Record:
			for _, f := range x.typ.fields {
				walk(x.values[f], depth+1)
			}
		case *starlarkstruct.Struct:
			for _, n := range x.AttrNames() {
				if a, err := x.Attr(n); err == nil {
					walk(a, depth+1)
				}
			}
		case *Host:
			if o := r.unknownHost(x.h); o != "" {
				add(o)
			}
		case *Secret:
			if x.tmpl != nil {
				plain(x.tmpl.data, depth+1)
			}
		}
	}
	walk(v, 0)
	return out
}

// describe makes plain data, as FromStarlark gives it, safe for events: a
// marker becomes ⟨unknown: origin⟩, and a string that is one marker becomes
// {"unknown": origin}. No token leaves the controller.
func (r *runtime) describe(v any) any {
	switch x := v.(type) {
	case string:
		if ms := markers(x); len(ms) == 1 && x == markerOpen+ms[0][0]+":"+ms[0][1]+"⟩" {
			return map[string]any{"unknown": r.originOf(ms[0][0], ms[0][1])}
		}
		return r.describeText(x)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = r.describe(e)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[r.describeText(k)] = r.describe(e)
		}
		return out
	}
	return v
}

// describeText puts ⟨unknown: origin⟩ in the place of each marker of s.
func (r *runtime) describeText(s string) string {
	var b strings.Builder
	for {
		i := strings.Index(s, markerOpen)
		if i < 0 {
			return b.String() + s
		}
		b.WriteString(s[:i])
		rest := s[i+len(markerOpen):]
		j := strings.Index(rest, "⟩")
		if j < 0 {
			return b.String() + "⟨unknown: a forged marker⟩"
		}
		token, id, _ := strings.Cut(rest[:j], ":")
		b.WriteString("⟨unknown: " + r.originOf(token, id) + "⟩")
		s = rest[j+len("⟩"):]
	}
}

// unknownHost is the origin of a host made from an Unknown address or name,
// or "".
func (r *runtime) unknownHost(h *fleet.Host) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.unknownHosts[h]
}

// builtinIsKnown is is_known(v): False when v is, or holds, an Unknown.
func builtinIsKnown(thr *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var v starlark.Value
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &v); err != nil {
		return nil, err
	}
	r, _ := thr.Local(localRuntime).(*runtime)
	if r == nil {
		return starlark.True, nil // a module that loads: no operation ran yet
	}
	return starlark.Bool(len(r.unknownsIn(v)) == 0), nil
}

// knownHostArgs makes the arguments of host() usable in check mode: an
// Unknown name becomes "unknown-<id>", any other Unknown argument is left
// out (its default stands) or, given by position, becomes its marker, and a
// name with markers is replaced too. It
// returns the origins found, which mark the host as unknown.
func (r *runtime) knownHostArgs(args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Tuple, []starlark.Tuple, []string) {
	var origins []string
	note := func(v starlark.Value) bool {
		found := r.unknownsIn(v)
		for _, o := range found {
			if !slices.Contains(origins, o) {
				origins = append(origins, o)
			}
		}
		return len(found) > 0
	}
	name := func() starlark.String {
		r.mu.Lock()
		defer r.mu.Unlock()
		return starlark.String(fmt.Sprintf("unknown-%d", len(r.unknownHosts)+1))
	}
	outArgs := slices.Clone(args)
	for i, v := range outArgs {
		if !note(v) {
			continue
		}
		if i == 0 {
			outArgs[i] = name()
		} else if u, ok := v.(*unknownVal); ok {
			outArgs[i] = starlark.String(u.String())
		}
	}
	outKw := make([]starlark.Tuple, 0, len(kwargs))
	for _, kv := range kwargs {
		if !note(kv[1]) {
			outKw = append(outKw, kv)
			continue
		}
		switch {
		case kv[0] == starlark.String("name"):
			outKw = append(outKw, starlark.Tuple{kv[0], name()})
		case kv[1].Type() == "string":
			outKw = append(outKw, kv) // markers in text: the address stays readable
		}
	}
	return outArgs, outKw, origins
}

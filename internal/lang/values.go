package lang

import (
	"errors"
	"fmt"
	"hash/fnv"
	"sort"
	"strings"
	"text/template"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"github.com/dihedron/sidera/internal/fleet"
	"github.com/dihedron/sidera/internal/sched"
	"github.com/dihedron/sidera/internal/secret"
)

// Secret is an opaque handle to a secret (spec §4): it shows its reference
// only, and cannot be printed, concatenated, compared or hashed.
//
// An operation can return one: its value is then held here, its reference
// names the output field, and the program can only pass it on.
type Secret struct {
	ref   secret.Ref
	value []byte          // set for a secret an operation returned
	tmpl  *secretTemplate // set for one template.render returned
}

// secretTemplate is a template whose data holds secrets: it is rendered when
// an operation needs the value (spec §4, Secrets).
type secretTemplate struct {
	t    *template.Template // nil for yaml.encode
	data map[string]any     // plain data, and *Secret where secrets go
	// yamlIndent is set for yaml.encode: the value is data["v"]
	yamlIndent int
}

var _ starlark.Comparable = (*Secret)(nil)

func (s *Secret) String() string        { return "<secret>" }
func (s *Secret) Type() string          { return "secret" }
func (s *Secret) Freeze()               {}
func (s *Secret) Truth() starlark.Bool  { return true }
func (s *Secret) Hash() (uint32, error) { return 0, errors.New("a secret cannot be hashed") }
func (s *Secret) AttrNames() []string   { return []string{"ref"} }

// MarshalJSON refuses: a secret has no JSON form, not even its reference.
func (s *Secret) MarshalJSON() ([]byte, error) {
	return nil, errors.New("a secret cannot be encoded")
}

// Ref is the reference the secret was made from.
func (s *Secret) Ref() secret.Ref { return s.ref }

// Attr gives a course the reference of the secret. There is no way to its
// value.
func (s *Secret) Attr(name string) (starlark.Value, error) {
	if name == "ref" {
		return starlark.String(s.ref.String()), nil
	}
	return nil, nil
}

func (s *Secret) CompareSameType(syntax.Token, starlark.Value, int) (bool, error) {
	return false, errors.New("secrets cannot be compared")
}

// Host is one target.
type Host struct {
	h    *fleet.Host
	vars *starlark.Dict
	as   string // the user of its operations, of as_user; empty: the login user
}

var (
	_ starlark.HasAttrs   = (*Host)(nil)
	_ starlark.Comparable = (*Host)(nil)
)

// NewHost wraps a fleet host.
func NewHost(h *fleet.Host) (*Host, error) {
	v, err := ToStarlark(h.Vars)
	if err != nil {
		return nil, fmt.Errorf("host %s: %w", h.Name, err)
	}
	return &Host{h: h, vars: v.(*starlark.Dict)}, nil
}

// Fleet returns the host it wraps.
func (h *Host) Fleet() *fleet.Host { return h.h }

// String writes the host as a call, with the user it was given by as_user.
func (h *Host) String() string {
	s := fmt.Sprintf("host(%q)", h.h.Name)
	if h.as != "" {
		s += fmt.Sprintf(".as_user(%q)", h.as)
	}
	return s
}
func (h *Host) Type() string         { return "host" }
func (h *Host) Freeze()              {}
func (h *Host) Truth() starlark.Bool { return true }

// Hash uses the name only: a host and the same host with as_user have the
// same hash, and differ in the comparison.
func (h *Host) Hash() (uint32, error) {
	f := fnv.New32a()
	_, _ = f.Write([]byte(h.h.Name)) // a hash does not fail
	return f.Sum32(), nil
}

func (h *Host) AttrNames() []string {
	return []string{"address", "as_user", "become", "groups", "jump", "name", "port", "runtime", "transport", "user", "vars"}
}

// Attr gives a course what the fleet says about the host, and as_user, which
// is the same host with its operations run as another user. Passwords are not
// among the attributes.
func (h *Host) Attr(name string) (starlark.Value, error) {
	switch name {
	case "name":
		return starlark.String(h.h.Name), nil
	case "address":
		return starlark.String(h.h.Address), nil
	case "port":
		return starlark.MakeInt(h.h.Port), nil
	case "user":
		return starlark.String(h.h.User), nil
	case "become":
		return starlark.String(h.h.Become), nil
	case "groups":
		t := make(starlark.Tuple, len(h.h.Groups))
		for i, g := range h.h.Groups {
			t[i] = starlark.String(g)
		}
		return t, nil
	case "vars":
		return h.vars, nil
	case "jump":
		if h.h.Jump == nil {
			return starlark.String(""), nil
		}
		return starlark.String(h.h.Jump.Name), nil
	case "runtime":
		return starlark.Bool(h.h.Runtime), nil
	case "transport":
		return starlark.String("ssh"), nil
	case "as_user":
		return asUser(func(user string) starlark.Value { return h.asUser(user) }), nil
	}
	return nil, nil
}

// asUser is the same host, whose operations run as user.
func (h *Host) asUser(user string) *Host { return &Host{h: h.h, vars: h.vars, as: user} }

// asUser is the method as_user(name) of a host and of a set of hosts.
func asUser(with func(user string) starlark.Value) *starlark.Builtin {
	return starlark.NewBuiltin("as_user", func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var user string
		if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &user); err != nil {
			return nil, err
		}
		if !userName.MatchString(user) {
			return nil, fmt.Errorf("%s: want a user name, got %q", b.Name(), user)
		}
		return with(user), nil
	})
}

// CompareSameType says whether two values are the same host with the same
// user. Hosts have no order.
func (h *Host) CompareSameType(op syntax.Token, y starlark.Value, _ int) (bool, error) {
	other := y.(*Host)
	same := h.h == other.h && h.as == other.as
	switch op {
	case syntax.EQL:
		return same, nil
	case syntax.NEQ:
		return !same, nil
	}
	return false, fmt.Errorf("hosts cannot be ordered with %s", op)
}

// HostSet is an ordered, de-duplicated set of hosts.
type HostSet struct {
	set   fleet.HostSet
	hosts []*Host
}

var (
	_ starlark.Indexable = (*HostSet)(nil)
	_ starlark.Sequence  = (*HostSet)(nil)
	_ starlark.Container = (*HostSet)(nil)
	_ starlark.HasBinary = (*HostSet)(nil)
	_ starlark.HasAttrs  = (*HostSet)(nil)
)

// hostCache keeps one Host value per fleet host, so that the same host
// is the same value wherever it appears.
type hostCache map[*fleet.Host]*Host

// get is the one Starlark value of a host, made at its first use.
func (c hostCache) get(h *fleet.Host) (*Host, error) {
	if v, ok := c[h]; ok {
		return v, nil
	}
	v, err := NewHost(h)
	if err != nil {
		return nil, err
	}
	c[h] = v
	return v, nil
}

// hostSet is the Starlark value of a set of hosts, in the order of the fleet.
func (r *runtime) hostSet(s fleet.HostSet) (*HostSet, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	hs := s.Hosts()
	out := &HostSet{set: s, hosts: make([]*Host, len(hs))}
	for i, h := range hs {
		v, err := r.hosts.get(h)
		if err != nil {
			return nil, err
		}
		out.hosts[i] = v
	}
	return out, nil
}

// Set returns the fleet set.
func (s *HostSet) Set() fleet.HostSet { return s.set }

// String writes the set as the names of its hosts.
func (s *HostSet) String() string {
	names := make([]string, len(s.hosts))
	for i, h := range s.hosts {
		names[i] = fmt.Sprintf("%q", h.h.Name)
	}
	return "hostset([" + strings.Join(names, ", ") + "])"
}

func (s *HostSet) Type() string               { return "hostset" }
func (s *HostSet) Freeze()                    {}
func (s *HostSet) Truth() starlark.Bool       { return len(s.hosts) > 0 }
func (s *HostSet) Hash() (uint32, error)      { return 0, errors.New("a hostset cannot be hashed") }
func (s *HostSet) Len() int                   { return len(s.hosts) }
func (s *HostSet) Index(i int) starlark.Value { return s.hosts[i] }
func (s *HostSet) Iterate() starlark.Iterator { return &hostIter{s: s} }
func (s *HostSet) AttrNames() []string        { return []string{"as_user", "filter", "names"} }

// Attr gives a course the methods of a set: names, filter and as_user, which
// gives every host the user.
func (s *HostSet) Attr(name string) (starlark.Value, error) {
	switch name {
	case "filter":
		return starlark.NewBuiltin("filter", s.filter), nil
	case "as_user":
		return asUser(func(user string) starlark.Value {
			out := &HostSet{set: s.set, hosts: make([]*Host, len(s.hosts))}
			for i, h := range s.hosts {
				out.hosts[i] = h.asUser(user)
			}
			return out
		}), nil
	}
	if name != "names" {
		return nil, nil
	}
	return starlark.NewBuiltin("names", func(*starlark.Thread, *starlark.Builtin, starlark.Tuple, []starlark.Tuple) (starlark.Value, error) {
		out := make([]starlark.Value, len(s.hosts))
		for i, h := range s.hosts {
			out[i] = starlark.String(h.h.Name)
		}
		return starlark.NewList(out), nil
	}), nil
}

// filter is hostset.filter(fn): the hosts for which fn returns a true value,
// in the order of the set.
func (s *HostSet) filter(thr *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var fn starlark.Callable
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &fn); err != nil {
		return nil, err
	}
	keep := map[*fleet.Host]bool{}
	for _, h := range s.hosts {
		v, err := starlark.Call(thr, fn, starlark.Tuple{h}, nil)
		if err != nil {
			return nil, err
		}
		keep[h.h] = bool(v.Truth())
	}
	return derive(s.set.Filter(func(h *fleet.Host) bool { return keep[h] }), s), nil
}

// Has is "host in hosts"; the user of the host does not matter.
func (s *HostSet) Has(y starlark.Value) (bool, error) {
	h, ok := y.(*Host)
	if !ok {
		return false, fmt.Errorf("'in hostset' needs a host, not %s", y.Type())
	}
	return s.set.Contains(h.h), nil
}

// Binary is the union (|), the intersection (&) and the difference (-) of two
// sets. A host that is in both keeps the user it has in the left one.
func (s *HostSet) Binary(op syntax.Token, y starlark.Value, side starlark.Side) (starlark.Value, error) {
	o, ok := y.(*HostSet)
	if !ok {
		return nil, nil
	}
	a, b := s, o
	if side == starlark.Right {
		a, b = o, s
	}
	var r fleet.HostSet
	switch op {
	case syntax.PIPE:
		r = a.set.Union(b.set)
	case syntax.AMP:
		r = a.set.Intersect(b.set)
	case syntax.MINUS:
		r = a.set.Minus(b.set)
	default:
		return nil, nil
	}
	return derive(r, a, b), nil
}

// derive builds the HostSet of r from the Host values of from; the first one
// that has a host says as which user.
func derive(r fleet.HostSet, from ...*HostSet) *HostSet {
	byHost := map[*fleet.Host]*Host{}
	for _, f := range from {
		for _, h := range f.hosts {
			if byHost[h.h] == nil {
				byHost[h.h] = h
			}
		}
	}
	hs := r.Hosts()
	out := &HostSet{set: r, hosts: make([]*Host, len(hs))}
	for i, h := range hs {
		out.hosts[i] = byHost[h]
	}
	return out
}

type hostIter struct {
	s *HostSet
	i int
}

// Next gives the hosts one after the other, as starlark.Iterator wants.
func (it *hostIter) Next(p *starlark.Value) bool {
	if it.i >= len(it.s.hosts) {
		return false
	}
	*p = it.s.hosts[it.i]
	it.i++
	return true
}

func (it *hostIter) Done() {}

// errorValue is the Error of spec §4: kind, message, host, op.
func errorValue(err error) starlark.Value {
	kind, host, op := "error", "", ""
	var te *sched.TimeoutError
	var fe *sched.FailError
	var ev *starlark.EvalError
	var oe *OpError
	msg := err.Error()
	switch {
	case errors.As(err, &te):
		kind, host, op = te.Kind(), te.Host, te.Op
	case errors.As(err, &fe):
		kind = "max_fail"
	case errors.Is(err, errFail):
		kind = "fail"
	}
	if errors.As(err, &ev) {
		msg = ev.Msg
	}
	if kind == "error" && errors.As(err, &oe) {
		kind, host, op, msg = oe.Kind, oe.Host, oe.Op, oe.Message
	}
	return attrs("error", map[string]starlark.Value{
		"kind":    starlark.String(kind),
		"message": starlark.String(msg),
		"host":    starlark.String(host),
		"op":      starlark.String(op),
	})
}

// object is a frozen, attribute-only value of a named type.
type object struct {
	typ    string
	fields map[string]starlark.Value
}

func attrs(typ string, fields map[string]starlark.Value) *object {
	return &object{typ: typ, fields: fields}
}

// String writes the object as a call with its fields, in the order of their
// names.
func (o *object) String() string {
	var b strings.Builder
	b.WriteString(o.typ + "(")
	for i, n := range o.AttrNames() {
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(&b, "%s = %s", n, o.fields[n])
	}
	return b.String() + ")"
}

func (o *object) Type() string                          { return o.typ }
func (o *object) Freeze()                               {}
func (o *object) Truth() starlark.Bool                  { return true }
func (o *object) Hash() (uint32, error)                 { return 0, fmt.Errorf("a %s cannot be hashed", o.typ) }
func (o *object) Attr(n string) (starlark.Value, error) { return o.fields[n], nil }

// AttrNames are the names of the fields, sorted.
func (o *object) AttrNames() []string {
	names := make([]string, 0, len(o.fields))
	for n := range o.fields {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// outcome is the Outcome of spec §4: ok, value, error.
func outcome(v starlark.Value, err error) *object {
	if err != nil {
		return attrs("outcome", map[string]starlark.Value{"ok": starlark.False, "value": starlark.None, "error": errorValue(err)})
	}
	if v == nil {
		v = starlark.None
	}
	return attrs("outcome", map[string]starlark.Value{"ok": starlark.True, "value": v, "error": starlark.None})
}

// PerHost is the result of a fan-out: an Outcome per host, in fleet
// order.
type PerHost struct {
	fan   sched.Fanout
	hosts *HostSet
	outs  map[*fleet.Host]*object
}

var (
	_ starlark.Mapping  = (*PerHost)(nil)
	_ starlark.HasAttrs = (*PerHost)(nil)
	_ starlark.Sequence = (*PerHost)(nil)
)

// newPerHost is what a course gets from a fan-out: the outcome of each host.
// A host that was skipped has an error that says so.
func newPerHost(f sched.Fanout, hosts *HostSet) *PerHost {
	p := &PerHost{fan: f, hosts: hosts, outs: map[*fleet.Host]*object{}}
	for _, o := range f.Outcomes() {
		v, _ := o.Value.(starlark.Value)
		var err error
		switch o.State {
		case sched.StateFailed, sched.StateCancelled:
			err = o.Err
		case sched.StateSkipped:
			err = errSkipped
		}
		p.outs[o.Host] = outcome(v, err)
	}
	return p
}

var errSkipped = errors.New("skipped: the body never started")

func (p *PerHost) String() string             { return fmt.Sprintf("perhost(%d hosts)", p.fan.Len()) }
func (p *PerHost) Type() string               { return "perhost" }
func (p *PerHost) Freeze()                    {}
func (p *PerHost) Truth() starlark.Bool       { return p.fan.Len() > 0 }
func (p *PerHost) Hash() (uint32, error)      { return 0, errors.New("a perhost cannot be hashed") }
func (p *PerHost) Len() int                   { return p.fan.Len() }
func (p *PerHost) Iterate() starlark.Iterator { return p.hosts.Iterate() }

// Get is results[host]; the user of the host does not matter.
func (p *PerHost) Get(k starlark.Value) (starlark.Value, bool, error) {
	h, ok := k.(*Host)
	if !ok {
		return nil, false, fmt.Errorf("perhost is indexed by host, not %s", k.Type())
	}
	o, ok := p.outs[h.h]
	if !ok {
		return nil, false, nil
	}
	return o, true, nil
}

func (p *PerHost) AttrNames() []string {
	return []string{"all_ok", "any_changed", "changed", "failed", "items", "ok", "values"}
}

// Attr gives a course the questions it asks of a fan-out: which hosts are ok,
// failed or changed, whether all are ok or any changed, and the values and
// the outcomes in the order of the fleet.
func (p *PerHost) Attr(name string) (starlark.Value, error) {
	method := func(fn func() starlark.Value) starlark.Value {
		return starlark.NewBuiltin(name, func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 0); err != nil {
				return nil, err
			}
			return fn(), nil
		})
	}
	// the hosts whose body returned a Result with changed = True
	changed := func() fleet.HostSet {
		return p.fan.OK().Filter(func(h *fleet.Host) bool {
			r, ok := p.outs[h].fields["value"].(*object)
			return ok && r.typ == resultType && r.fields["changed"] == starlark.True
		})
	}
	switch name {
	case "any_changed":
		return starlark.Bool(changed().Len() > 0), nil
	case "changed":
		return method(func() starlark.Value { return derive(changed(), p.hosts) }), nil
	case "all_ok":
		return starlark.Bool(p.fan.Count(sched.StateOK) == p.fan.Len()), nil
	case "ok":
		return method(func() starlark.Value { return derive(p.fan.OK(), p.hosts) }), nil
	case "failed":
		return method(func() starlark.Value { return derive(p.fan.Failed(), p.hosts) }), nil
	case "values":
		return method(func() starlark.Value {
			var vs []starlark.Value
			for _, v := range p.fan.Values() {
				sv, _ := v.(starlark.Value)
				if sv == nil {
					sv = starlark.None
				}
				vs = append(vs, sv)
			}
			return starlark.NewList(vs)
		}), nil
	case "items":
		return method(func() starlark.Value {
			var items []starlark.Value
			for _, h := range p.hosts.hosts {
				items = append(items, starlark.Tuple{h, p.outs[h.h]})
			}
			return starlark.NewList(items)
		}), nil
	}
	return nil, nil
}

// Future is the handle spawn returns; only join consumes it.
type Future struct{ f *sched.Future }

func (f *Future) String() string        { return fmt.Sprintf("future(%q)", f.f.ID()) }
func (f *Future) Type() string          { return "future" }
func (f *Future) Freeze()               {}
func (f *Future) Truth() starlark.Bool  { return true }
func (f *Future) Hash() (uint32, error) { return 0, errors.New("a future cannot be hashed") }

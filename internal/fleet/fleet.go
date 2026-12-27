// Package fleet is the engine's model of the hosts it acts on (spec §5):
// hosts, groups and their variables, merged by one explicit rule at build
// time, then frozen. Programs select from it with an expression language and
// combine selections as HostSets; a --limit narrows every selection.
package fleet

import (
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"sync/atomic"

	"github.com/dihedron/sidera/internal/secret"
	"golang.org/x/crypto/ssh"
)

// DefaultPort is the SSH port of a host that names none.
const DefaultPort = 22

var (
	namePattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,252}$`)
	identPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
)

// Access is how the engine reaches a host and escalates there. A group may
// set it for its hosts; it merges as variables do.
type Access struct {
	Jump           string     // the fleet host to connect through
	Password       secret.Ref // of the login user, for hosts without keys
	BecomePassword secret.Ref // what sudo asks for
	SSHKey         secret.Ref // the private key to log in with, instead of the operator's
}

// Spec describes a host to add.
type Spec struct {
	Name    string
	Address string // defaults to Name
	Port    int    // defaults to DefaultPort
	User    string
	Become  string // privilege escalation: "", "sudo" or "doas"
	Groups  []string
	Vars    map[string]any
	// HostKeys, when set, are the only keys the host may present (spec §5):
	// known_hosts is not used for it.
	HostKeys []ssh.PublicKey
	// HostKeysFrom says who supplied HostKeys, such as "plugin lxd";
	// empty for host_key of host().
	HostKeysFrom string
	// Unreachable, when set, is why a fleet source has no address for the
	// host: it is never dialled, and Address stays empty.
	Unreachable string
	// JumpHost, for NewHost only, is the host to connect through, instead
	// of Jump: a host made at run time, which has no name in the fleet.
	JumpHost *Host
	Access
}

// Host is one target. Its fields and Vars are read-only once built.
type Host struct {
	Name    string
	Address string
	Port    int
	User    string
	Become  string
	Groups  []string
	Vars    map[string]any
	// Jump is the host to connect through; nil for a direct connection.
	Jump *Host
	// Password, BecomePassword and SSHKey are zero when there is none.
	Password       secret.Ref
	BecomePassword secret.Ref
	SSHKey         secret.Ref
	// HostKeys, when set, replace known_hosts for this host.
	HostKeys []ssh.PublicKey
	// HostKeysFrom as in Spec.
	HostKeysFrom string
	// Unreachable as in Spec.
	Unreachable string
	// Runtime is true for a host made by the program (spec §5), not loaded
	// from the fleet.
	Runtime bool

	origins map[string]string
	ord     uint64 // position: fleet hosts first, then runtime hosts
}

// Origin says where a variable of the host came from: "host <name>" or
// "group <name>"; empty if the host has no such variable.
func (h *Host) Origin(key string) string { return h.origins[key] }

type group struct {
	name   string
	vars   map[string]any
	access Access
}

// Builder assembles a fleet; it is not safe for concurrent use.
type Builder struct {
	groups map[string]*group
	order  []string
	hosts  []*hostSpec
	names  map[string]bool
}

type hostSpec struct {
	Spec
	vars map[string]any
}

// NewBuilder returns an empty builder.
func NewBuilder() *Builder {
	return &Builder{groups: map[string]*group{}, names: map[string]bool{}}
}

// AddGroup declares a group, its variables and how its hosts are reached.
func (b *Builder) AddGroup(name string, vars map[string]any, access Access) error {
	if !namePattern.MatchString(name) {
		return fmt.Errorf("fleet: invalid group name %q", name)
	}
	if b.groups[name] != nil {
		return fmt.Errorf("fleet: group %q declared twice", name)
	}
	v, err := normalizeVars(vars)
	if err != nil {
		return fmt.Errorf("fleet: group %s: %w", name, err)
	}
	b.groups[name] = &group{name: name, vars: v, access: access}
	b.order = append(b.order, name)
	return nil
}

// AddHost declares a host. Its groups may be declared before or after it;
// Build checks that they all exist.
func (b *Builder) AddHost(s Spec) error {
	if s.JumpHost != nil {
		return fmt.Errorf("fleet: host %s: a jump host value is for hosts made at run time", s.Name)
	}
	if err := check(s); err != nil {
		return err
	}
	if b.names[s.Name] {
		return fmt.Errorf("fleet: host %q declared twice", s.Name)
	}
	v, err := normalizeVars(s.Vars)
	if err != nil {
		return fmt.Errorf("fleet: host %s: %w", s.Name, err)
	}
	b.names[s.Name] = true
	b.hosts = append(b.hosts, &hostSpec{Spec: s, vars: v})
	return nil
}

// check refuses a host whose own fields are wrong. What depends on other
// hosts or on its groups is checked by Build.
func check(s Spec) error {
	if !namePattern.MatchString(s.Name) {
		return fmt.Errorf("fleet: invalid host name %q", s.Name)
	}
	if s.Port < 0 || s.Port > 65535 {
		return fmt.Errorf("fleet: host %s: invalid port %d", s.Name, s.Port)
	}
	switch s.Become {
	case "", "sudo", "doas":
	default:
		return fmt.Errorf("fleet: host %s: become must be sudo or doas, not %q", s.Name, s.Become)
	}
	if s.Jump == s.Name {
		return fmt.Errorf("fleet: host %s: it cannot be its own jump host", s.Name)
	}
	seen := map[string]bool{}
	for _, g := range s.Groups {
		if seen[g] {
			return fmt.Errorf("fleet: host %s is in group %q twice", s.Name, g)
		}
		seen[g] = true
	}
	return nil
}

// Build merges the variables of every host (its groups' first, then its
// own, which override them) and freezes the result. Two groups of one host
// that give a key different values are an error naming both, unless the
// host sets the key itself: there is no precedence between groups. Every
// problem is reported, not only the first.
func (b *Builder) Build() (*Fleet, error) {
	var errs []error
	inv := &Fleet{byName: map[string]*Host{}, groups: map[string][]*Host{}, order: slices.Clone(b.order), next: &atomic.Uint64{}}
	jumps := map[*Host]string{}
	var ord uint64
	for _, s := range b.hosts {
		h := &Host{
			Name: s.Name, Address: s.Address, Port: s.Port, User: s.User, Become: s.Become,
			Groups: slices.Clone(s.Groups), Vars: map[string]any{}, HostKeys: slices.Clone(s.HostKeys), HostKeysFrom: s.HostKeysFrom, Unreachable: s.Unreachable, origins: map[string]string{}, ord: ord,
		}
		if h.Address == "" && h.Unreachable == "" {
			h.Address = h.Name
		}
		if h.Port == 0 {
			h.Port = DefaultPort
		}
		for _, gname := range s.Groups {
			g := b.groups[gname]
			if g == nil {
				errs = append(errs, fmt.Errorf("fleet: host %s: unknown group %q", s.Name, gname))
				continue
			}
			for _, k := range sortedKeys(g.vars) {
				v := g.vars[k]
				if _, own := s.vars[k]; own {
					continue // the host sets it: no ambiguity between its groups
				}
				if prev, ok := h.Vars[k]; ok && !reflect.DeepEqual(prev, v) {
					errs = append(errs, fmt.Errorf("fleet: host %s: %q is %s in %s and %s in group %s", s.Name, k, show(prev), h.origins[k], show(v), gname))
					continue
				}
				if _, ok := h.Vars[k]; !ok {
					h.Vars[k], h.origins[k] = v, "group "+gname
				}
			}
			inv.groups[gname] = append(inv.groups[gname], h)
		}
		for k, v := range s.vars {
			h.Vars[k], h.origins[k] = v, "host "+s.Name
		}
		a, err := b.access(s)
		if err != nil {
			errs = append(errs, err)
		}
		h.Password, h.BecomePassword, h.SSHKey = a.Password, a.BecomePassword, a.SSHKey
		jumps[h] = a.Jump
		inv.hosts = append(inv.hosts, h)
		inv.byName[h.Name] = h
		ord++
	}
	for _, h := range inv.hosts {
		if name := jumps[h]; name != "" {
			if h.Jump = inv.byName[name]; h.Jump == nil {
				errs = append(errs, fmt.Errorf("fleet: host %s: unknown jump host %q", h.Name, name))
			}
		}
	}
	for _, h := range inv.hosts {
		// a chain longer than the fleet goes round
		n := 0
		for j := h.Jump; j != nil && n <= len(inv.hosts); j = j.Jump {
			n++
		}
		if n > len(inv.hosts) {
			errs = append(errs, fmt.Errorf("fleet: host %s: its jump hosts form a loop", h.Name))
		}
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	inv.next.Store(1 << 32)
	return inv, nil
}

// access merges how a host is reached: its own settings, then its groups'.
// A group's jump host is reached without itself.
func (b *Builder) access(s *hostSpec) (Access, error) {
	a := s.Access
	var errs []error
	from := map[string]string{}
	for _, name := range s.Groups {
		g := b.groups[name]
		if g == nil {
			continue // reported with the variables
		}
		ga := g.access
		if ga.Jump == s.Name {
			ga.Jump = ""
		}
		errs = append(errs,
			mergeField(s, "jump", s.Jump, ga.Jump, &a.Jump, name, from),
			mergeField(s, "password", s.Password, ga.Password, &a.Password, name, from),
			mergeField(s, "become_password", s.BecomePassword, ga.BecomePassword, &a.BecomePassword, name, from),
			mergeField(s, "ssh_key", s.SSHKey, ga.SSHKey, &a.SSHKey, name, from))
	}
	return a, errors.Join(errs...)
}

// mergeField takes the value v that a group gives for a field of a host into
// dst. The host's own value wins over those of its groups. Two groups that
// give different values are an error that names both: no order of groups
// decides, as the language has no precedence of variables. from keeps which
// group gave the value.
func mergeField[T comparable](s *hostSpec, field string, own, v T, dst *T, group string, from map[string]string) error {
	var zero T
	if own != zero || v == zero || *dst == v {
		return nil
	}
	if *dst != zero {
		return fmt.Errorf("fleet: host %s: %s is %v in group %s and %v in group %s", s.Name, field, *dst, from[field], v, group)
	}
	*dst, from[field] = v, group
	return nil
}

// show writes a value for an error message, a string in quotes.
func show(v any) string {
	if s, ok := v.(string); ok {
		return fmt.Sprintf("%q", s)
	}
	return fmt.Sprintf("%v", v)
}

// Fleet is a frozen set of hosts and groups, possibly limited.
type Fleet struct {
	hosts  []*Host
	byName map[string]*Host
	groups map[string][]*Host
	order  []string
	next   *atomic.Uint64 // positions of runtime hosts, shared by limited copies

	limited   bool
	limit     HostSet
	limitExpr string
}

// Host finds a host by name, whatever the limit; nil if there is none.
func (inv *Fleet) Host(name string) *Host { return inv.byName[name] }

// Groups are the group names, in declaration order.
func (inv *Fleet) Groups() []string { return slices.Clone(inv.order) }

// All is every host within the limit.
func (inv *Fleet) All() HostSet { return inv.within(NewHostSet(inv.hosts...)) }

// Group is the members of a group within the limit; empty if it does not exist.
func (inv *Fleet) Group(name string) HostSet { return inv.within(NewHostSet(inv.groups[name]...)) }

// Select evaluates a selection expression within the limit.
func (inv *Fleet) Select(expr string) (HostSet, error) {
	e, err := Parse(expr)
	if err != nil {
		return HostSet{}, err
	}
	return inv.All().Filter(e.Match), nil
}

// Limit returns the fleet with every selection narrowed to expr (the
// CLI's --limit); limits compose.
func (inv *Fleet) Limit(expr string) (*Fleet, error) {
	sel, err := inv.Select(expr)
	if err != nil {
		return nil, fmt.Errorf("--limit: %w", err)
	}
	out := *inv
	out.limited, out.limit = true, sel
	out.limitExpr = expr
	if inv.limitExpr != "" {
		out.limitExpr = "(" + inv.limitExpr + ") and (" + expr + ")"
	}
	return &out, nil
}

// LimitExpr is the limit in force, for the run header; empty if none.
func (inv *Fleet) LimitExpr() string { return inv.limitExpr }

// within leaves of s the hosts that --limit allows.
func (inv *Fleet) within(s HostSet) HostSet {
	if !inv.limited {
		return s
	}
	return s.Intersect(inv.limit)
}

// NewHost makes a host at run time (spec §5): an ordinary value, not added
// to the fleet, placed after every fleet host in HostSets. Its
// groups are labels only: no group variables are merged into it.
func (inv *Fleet) NewHost(s Spec) (*Host, error) {
	if err := check(s); err != nil {
		return nil, err
	}
	if inv.byName[s.Name] != nil {
		return nil, fmt.Errorf("fleet: host %q already exists in the fleet", s.Name)
	}
	v, err := normalizeVars(s.Vars)
	if err != nil {
		return nil, fmt.Errorf("fleet: host %s: %w", s.Name, err)
	}
	jump := s.JumpHost
	if jump == nil {
		if jump = inv.byName[s.Jump]; s.Jump != "" && jump == nil {
			return nil, fmt.Errorf("fleet: host %s: unknown jump host %q", s.Name, s.Jump)
		}
	}
	h := &Host{Name: s.Name, Address: s.Address, Port: s.Port, User: s.User, Become: s.Become,
		Jump: jump, Password: s.Password, BecomePassword: s.BecomePassword, SSHKey: s.SSHKey, HostKeys: slices.Clone(s.HostKeys),
		Groups: slices.Clone(s.Groups), Vars: v, Runtime: true, origins: map[string]string{}, ord: inv.next.Add(1)}
	if h.Address == "" {
		h.Address = h.Name
	}
	if h.Port == 0 {
		h.Port = DefaultPort
	}
	for k := range v {
		h.origins[k] = "host " + s.Name
	}
	return h, nil
}

// normalizeVars checks names and copies values into the types the engine
// uses: string, bool, int64, float64, []any and map[string]any.
func normalizeVars(vars map[string]any) (map[string]any, error) {
	out := make(map[string]any, len(vars))
	for k, v := range vars {
		if !identPattern.MatchString(k) {
			return nil, fmt.Errorf("invalid variable name %q", k)
		}
		n, err := normalize(v)
		if err != nil {
			return nil, fmt.Errorf("variable %s: %w", k, err)
		}
		out[k] = n
	}
	return out, nil
}

// normalize gives a variable the few types that a course knows: every integer
// becomes int64, every float float64, every list []any and every map
// map[string]any, at any depth. A type without an equivalent is an error,
// also uint64, whose values may not fit.
func normalize(v any) (any, error) {
	switch x := v.(type) {
	case nil, string, bool, int64, float64, secret.Ref:
		return x, nil
	case int:
		return int64(x), nil
	case int8:
		return int64(x), nil
	case int16:
		return int64(x), nil
	case int32:
		return int64(x), nil
	case uint8:
		return int64(x), nil
	case uint16:
		return int64(x), nil
	case uint32:
		return int64(x), nil
	case float32:
		return float64(x), nil
	case []string:
		out := make([]any, len(x))
		for i, s := range x {
			out[i] = s
		}
		return out, nil
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			n, err := normalize(e)
			if err != nil {
				return nil, err
			}
			out[i] = n
		}
		return out, nil
	case map[string]string:
		out := make(map[string]any, len(x))
		for k, s := range x {
			out[k] = s
		}
		return out, nil
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			n, err := normalize(e)
			if err != nil {
				return nil, err
			}
			out[k] = n
		}
		return out, nil
	default:
		return nil, fmt.Errorf("unsupported value of type %T", v)
	}
}

// sortedKeys makes the order of a map the same in every run, for errors and
// output.
func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// Var is a host variable with where it came from.
type Var struct {
	Value  any    `json:"value"`
	Origin string `json:"origin"`
}

// HostView is a host as "fleet show" and the run record present it.
type HostView struct {
	Name    string `json:"name"`
	Address string `json:"address,omitempty"`
	Port    int    `json:"port"`
	User    string `json:"user,omitempty"`
	Become  string `json:"become,omitempty"`
	Jump    string `json:"jump,omitempty"`
	// references, never values
	Password       string `json:"password,omitempty"`
	BecomePassword string `json:"become_password,omitempty"`
	SSHKey         string `json:"ssh_key,omitempty"`
	// SHA256 fingerprints of host_key
	HostKeys []string `json:"host_keys,omitempty"`
	// who supplied them, such as "plugin lxd"; empty for host()
	HostKeysFrom string `json:"host_keys_from,omitempty"`
	// why its fleet source has no address for it; it is never dialled
	Unreachable string         `json:"unreachable,omitempty"`
	Groups      []string       `json:"groups"`
	Vars        map[string]Var `json:"vars"`
}

// Describe returns the hosts within the limit, in fleet order, with
// their merged variables and the origin of each.
func (inv *Fleet) Describe() []HostView {
	var out []HostView
	for _, h := range inv.All().Hosts() {
		v := HostView{Name: h.Name, Address: h.Address, Port: h.Port, User: h.User, Become: h.Become,
			Groups: append([]string{}, h.Groups...), Vars: map[string]Var{}}
		if h.Jump != nil {
			v.Jump = h.Jump.Name
		}
		if h.Password != (secret.Ref{}) {
			v.Password = h.Password.String()
		}
		if h.BecomePassword != (secret.Ref{}) {
			v.BecomePassword = h.BecomePassword.String()
		}
		if h.SSHKey != (secret.Ref{}) {
			v.SSHKey = h.SSHKey.String()
		}
		v.HostKeysFrom, v.Unreachable = h.HostKeysFrom, h.Unreachable
		for _, k := range h.HostKeys {
			v.HostKeys = append(v.HostKeys, ssh.FingerprintSHA256(k))
		}
		for k, val := range h.Vars {
			v.Vars[k] = Var{Value: val, Origin: h.Origin(k)}
		}
		out = append(out, v)
	}
	return out
}

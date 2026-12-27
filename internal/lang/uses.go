package lang

import (
	"cmp"
	"maps"
	"slices"
	"strings"

	"go.starlark.net/resolve"
	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

// Use is an operation that a module may call, with what it does and where
// (.specs/sidera-operation-marks.md §4).
type Use struct {
	Name string `json:"name"` // namespace.name; the name is * for a whole namespace that is unknown
	// Effect is reads, ensures or acts; unknown for an operation of a plugin
	// that the project does not have.
	Effect string `json:"effect"`
	// On is where the effect is: hosts, API or controller; "" if unknown.
	On string `json:"on,omitempty"`
	// Claimed says that the effect is the word of the course's author, whose
	// script the operation runs.
	Claimed bool `json:"claimed,omitempty"`
}

// The places of an effect.
const (
	onHosts      = "hosts"
	onAPI        = "API"
	onController = "controller"
)

// Effect is the mark of the operation: reads, ensures or acts.
func (o *Operation) Effect() string {
	return strings.ToLower(strings.TrimPrefix(o.Desc.GetEffect().String(), "EFFECT_"))
}

// Use describes the operation for a report.
func (o *Operation) Use() Use {
	u := Use{Name: o.Name(), Effect: o.Effect(), On: onController, Claimed: o.Desc.GetClaimed()}
	switch {
	case o.Desc.GetChangesController():
	case o.Desc.GetKind() == pluginv1.OperationKind_OPERATION_KIND_TARGET:
		u.On = onHosts
	case o.Desc.GetKind() == pluginv1.OperationKind_OPERATION_KIND_API:
		u.On = onAPI
	}
	return u
}

// Uses lists the operations that the source of a module names, sorted by
// name, without running it. It may list too many, never too few: an operation
// counts when it is named, called or not, and all those of a namespace count
// when the module uses the namespace as a value, since they may then be called
// under any name, by this module or by another.
//
// A module answers for the namespaces it loads from @op// itself, not for one
// that it gets from another module, which lists it.
func Uses(rel string, src []byte, reg *Registry) ([]Use, error) {
	s, err := readSource(rel, src)
	if err != nil {
		return nil, err
	}
	found := map[string]Use{}
	for _, st := range s.file.Stmts {
		s.scan(st, reg, found, func(*syntax.Ident) {})
	}
	return sorted(found), nil
}

// sorted gives the operations found by name, in order.
func sorted(found map[string]Use) []Use {
	return slices.SortedFunc(maps.Values(found), func(a, b Use) int { return cmp.Compare(a.Name, b.Name) })
}

// source is a module as its text says it, for the reports: which names its top
// level binds, and to what. A name is known by its first binding, which is the
// same wherever the module uses it (key).
type source struct {
	file   *syntax.File
	spaces map[*syntax.Ident]string        // names of operation namespaces
	loads  map[*syntax.Ident]loaded        // names from other modules
	binds  map[*syntax.Ident][]syntax.Stmt // names that it defines, and the statements that do
	names  map[string]*syntax.Ident        // the keys of binds, by name
	// always are the statements that may put a function where a name does not
	// show it, as OPS.append(cmd.run) does: they count in every course that
	// loads the module.
	always []syntax.Stmt
}

// loaded is a name of another module.
type loaded struct{ label, name string }

// readSource parses a module and finds what its top level binds.
func readSource(rel string, src []byte) (*source, error) {
	f, err := fileOptions.Parse(rel, src, 0)
	if err != nil {
		return nil, err
	}
	if err := resolve.File(f, Predeclared(rel).Has, starlark.Universe.Has); err != nil {
		return nil, err
	}
	return newSource(f), nil
}

// newSource finds what the top level of a module binds, once resolve.File has
// bound its names. A name that it could not bind is left out.
func newSource(f *syntax.File) *source {
	s := &source{file: f, spaces: map[*syntax.Ident]string{}, loads: map[*syntax.Ident]loaded{}, binds: map[*syntax.Ident][]syntax.Stmt{}, names: map[string]*syntax.Ident{}}
	bind := func(id *syntax.Ident, st syntax.Stmt) {
		if b := key(id); b != nil {
			s.binds[b], s.names[id.Name] = append(s.binds[b], st), b
		}
	}
	for _, st := range f.Stmts {
		switch st := st.(type) {
		case *syntax.LoadStmt:
			label := st.ModuleName()
			for i, to := range st.To {
				if b := key(to); b == nil {
					continue
				} else if ns, ok := strings.CutPrefix(label, "@op//"); ok {
					s.spaces[b] = ns
				} else {
					s.loads[b] = loaded{label, st.From[i].Name}
				}
			}
		case *syntax.DefStmt:
			bind(st.Name, st)
			for _, p := range st.Params { // the defaults are made as the module loads
				if hides(p) {
					s.always = append(s.always, st)
					break
				}
			}
		case *syntax.AssignStmt:
			switch to := st.LHS.(type) {
			case *syntax.Ident:
				bind(to, st)
				if hides(st.RHS) {
					s.always = append(s.always, st)
				}
			default: // OPS["run"] = cmd.run, or a, b = ...
				s.always = append(s.always, st)
			}
		default:
			s.always = append(s.always, st)
		}
	}
	return s
}

// hides tells whether evaluating e may change a value that another name has:
// it calls something other than a builtin that only makes a value.
func hides(e syntax.Expr) bool {
	hidden := false
	syntax.Walk(e, func(n syntax.Node) bool {
		if call, ok := n.(*syntax.CallExpr); ok {
			fn := call.Fn
			if dot, ok := fn.(*syntax.DotExpr); ok { // param.string(...)
				fn = dot.X
			}
			id, ok := fn.(*syntax.Ident)
			if b := (*resolve.Binding)(nil); ok {
				b = binding(id)
				ok = b != nil && (b.Scope == resolve.Predeclared || b.Scope == resolve.Universal && id.Name != "sorted" && id.Name != "min" && id.Name != "max") // these three call the function in key
			}
			hidden = hidden || !ok
		}
		return !hidden
	})
	return hidden
}

// scan adds the operations that a part of the module names to found, and
// calls name for every other name in it, by its first binding.
func (s *source) scan(part syntax.Node, reg *Registry, found map[string]Use, name func(*syntax.Ident)) {
	syntax.Walk(part, func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.LoadStmt:
			return false // it binds the names, and uses none
		case *syntax.DotExpr:
			if id, ok := n.X.(*syntax.Ident); ok {
				if ns, ok := s.spaces[key(id)]; ok {
					reg.addUses(found, ns, n.Name.Name)
					return false
				}
			}
		case *syntax.Ident:
			if b := key(n); b == nil {
				break
			} else if ns, ok := s.spaces[b]; ok {
				reg.addUses(found, ns, "*")
			} else {
				name(b)
			}
		}
		return true
	})
}

// addUses adds the operation ns.name to found, or all those of the namespace
// if name is *.
func (r *Registry) addUses(found map[string]Use, ns, name string) {
	ops := r.namespaces[ns]
	if o := ops[name]; o != nil {
		ops = map[string]*Operation{name: o}
	} else if name != "*" || len(ops) == 0 {
		found[ns+"."+name] = Use{Name: ns + "." + name, Effect: "unknown"}
		return
	}
	for _, o := range ops {
		// connect makes an endpoint, and does nothing until an operation uses it
		if o.Desc.GetKind() != pluginv1.OperationKind_OPERATION_KIND_CONNECT {
			found[o.Name()] = o.Use()
		}
	}
}

// reach finds the operations that a course may run, by module: those that its
// entry function names, or a function or a value that it names, and so on
// through the modules. mods has the modules by label, and label gives the
// label of what a module loads.
//
// A module that mods does not have is listed as an unknown operation.
//
// Nothing is missed: a function can be called only by its name or through a
// value, and the value was made by a statement that names the function: that
// statement is found by the name of the value, or is one of source.always.
func reach(mods map[string]*source, entry loaded, label func(from, load string) string, reg *Registry) map[string][]Use {
	found := map[string]map[string]Use{}
	done := map[syntax.Stmt]bool{}
	var follow func(at string, st syntax.Stmt)
	// name follows a name at the top level of a module
	name := func(at loaded) {
		if s := mods[at.label]; s != nil {
			for _, st := range s.binds[s.names[at.name]] {
				follow(at.label, st)
			}
		}
	}
	follow = func(at string, st syntax.Stmt) {
		if done[st] {
			return
		}
		done[st] = true
		s := mods[at]
		if found[at] == nil {
			found[at] = map[string]Use{}
		}
		s.scan(st, reg, found[at], func(id *syntax.Ident) {
			if l, ok := s.loads[id]; ok {
				to := label(at, l.label)
				if mods[to] == nil && !strings.HasPrefix(to, "@std//") { // which runs none
					found[at][to] = Use{Name: to, Effect: "unknown"}
				}
				name(loaded{to, l.name})
				return
			}
			for _, st := range s.binds[id] {
				follow(at, st)
			}
		})
	}
	for at, s := range mods {
		for _, st := range s.always {
			follow(at, st)
		}
	}
	name(entry)
	out := map[string][]Use{}
	for at, ops := range found {
		if len(ops) > 0 {
			out[at] = sorted(ops)
		}
	}
	return out
}

// FunctionUses lists, for each function at the top level of a module, the
// operations that it may run, in that module or in those it loads. read gives
// the source of a module by its label; one that it cannot give is listed among
// the operations as unknown. Nothing is run.
func FunctionUses(label string, read func(label string) ([]byte, error), reg *Registry) (map[string][]Use, error) {
	src, err := read(label)
	if err != nil {
		return nil, err
	}
	first, err := readSource(label, src)
	if err != nil {
		return nil, err
	}
	to := func(from, load string) string {
		if l, err := inside(from, load); err == nil {
			return l
		}
		return load
	}
	mods := map[string]*source{label: first}
	for next := []string{label}; len(next) > 0; next = next[1:] {
		for _, l := range mods[next[0]].loads {
			l := to(next[0], l.label)
			if _, seen := mods[l]; seen {
				continue
			}
			mods[l] = nil
			src, err := read(l)
			if err != nil {
				continue
			}
			if s, err := readSource(l, src); err == nil {
				mods[l] = s
				next = append(next, l)
			}
		}
	}
	maps.DeleteFunc(mods, func(_ string, s *source) bool { return s == nil })
	out := map[string][]Use{}
	for name, at := range first.names {
		if _, ok := first.binds[at][0].(*syntax.DefStmt); !ok {
			continue
		}
		all := map[string]Use{}
		for _, uses := range reach(mods, loaded{label, name}, to, reg) {
			for _, u := range uses {
				all[u.Name] = u
			}
		}
		out[name] = sorted(all)
	}
	return out, nil
}

// Summary says in a line what a list of operations does and where, such as
// "acts on hosts; reads on hosts, controller". With names, each place has the
// operations: "reads on hosts (cmd.query*)", where * marks one that is claimed.
func Summary(uses []Use, names bool) string {
	if len(uses) == 0 {
		return "runs no operation"
	}
	var (
		parts   []string
		claimed []string // the names of the operations that are
		only    = true   // it reads, and nothing else
	)
	for _, effect := range []string{"unknown", "acts", "ensures", "reads"} {
		on := map[string][]string{} // place -> operations
		for _, u := range uses {
			if u.Effect != effect {
				continue
			}
			name := u.Name
			if u.Claimed {
				name += "*"
				if !slices.Contains(claimed, u.Name) {
					claimed = append(claimed, u.Name)
				}
			}
			if !slices.Contains(on[u.On], name) {
				on[u.On] = append(on[u.On], name)
			}
		}
		if len(on) == 0 {
			continue
		}
		only = only && effect == "reads"
		if effect == "unknown" {
			// the names say which plugin is missing, so they are always there
			parts = append(parts, "unknown ("+strings.Join(on[""], " ")+")")
			continue
		}
		var places []string
		for _, place := range []string{onHosts, onAPI, onController} {
			if ops := on[place]; len(ops) > 0 {
				if names {
					place += " (" + strings.Join(ops, " ") + ")"
				}
				places = append(places, place)
			}
		}
		parts = append(parts, effect+" on "+strings.Join(places, ", "))
	}
	s := strings.Join(parts, "; ")
	if only {
		s = "only " + s
	}
	if len(claimed) > 0 {
		if names {
			s += "; *: as its author says"
		} else {
			slices.Sort(claimed)
			s += "; as its author says of the scripts of " + toolsList(claimed)
		}
	}
	return s
}

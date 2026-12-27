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

// use describes the operation for a report.
func (o *Operation) use() Use {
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
	f, err := fileOptions.Parse(rel, src, 0)
	if err != nil {
		return nil, err
	}
	if err := resolve.File(f, Predeclared(rel).Has, starlark.Universe.Has); err != nil {
		return nil, err
	}
	// spaces maps the first binding of a name to the namespace it stands for
	spaces := map[*syntax.Ident]string{}
	for _, s := range f.Stmts {
		if ls, ok := s.(*syntax.LoadStmt); ok {
			if ns, ok := strings.CutPrefix(ls.ModuleName(), "@op//"); ok {
				for _, to := range ls.To {
					if b := key(to); b != nil {
						spaces[b] = ns
					}
				}
			}
		}
	}
	found := map[string]Use{}
	// add counts the operation ns.name, or all those of ns if name is "*"
	add := func(ns, name string) {
		ops := reg.namespaces[ns]
		if o := ops[name]; o != nil {
			ops = map[string]*Operation{name: o}
		} else if name != "*" || len(ops) == 0 {
			found[ns+"."+name] = Use{Name: ns + "." + name, Effect: "unknown"}
			return
		}
		for _, o := range ops {
			// connect makes an endpoint, and does nothing until an operation uses it
			if o.Desc.GetKind() != pluginv1.OperationKind_OPERATION_KIND_CONNECT {
				found[o.Name()] = o.use()
			}
		}
	}
	syntax.Walk(f, func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.LoadStmt:
			return false // it binds the names, and uses none
		case *syntax.DotExpr:
			if id, ok := n.X.(*syntax.Ident); ok {
				if ns, ok := spaces[key(id)]; ok {
					add(ns, n.Name.Name)
					return false
				}
			}
		case *syntax.Ident:
			if ns, ok := spaces[key(n)]; ok {
				add(ns, "*")
			}
		}
		return true
	})
	return slices.SortedFunc(maps.Values(found), func(a, b Use) int { return cmp.Compare(a.Name, b.Name) }), nil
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

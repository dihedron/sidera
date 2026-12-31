package lang

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"

	"github.com/dihedron/sidera/internal/fleet"
	"github.com/dihedron/sidera/internal/secret"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

// Provider is a running plugin; *plugin.Plugin implements it.
type Provider interface {
	Manifest() *pluginv1.Manifest
	// Call runs Check, or Apply, within scope.
	Call(ctx context.Context, s Scope, apply bool, req *pluginv1.CallRequest) (*pluginv1.CallResponse, error)
	Connect(ctx context.Context, req *pluginv1.ConnectRequest) error
	Disconnect(ctx context.Context, endpointID string) error
}

// Deferrer is a Provider whose calls may leave scriptlets for the end of the
// run, such as the removal of a temporary directory. They are recorded with
// the call, for a resumed run, which does not make it again.
type Deferrer interface {
	// Deferred returns, once, what the calls of a task left.
	Deferred(taskID string) ([][]byte, error)
	// Defer leaves them again.
	Defer(s Scope, scriptlets [][]byte) error
}

// Scope is what a call may reach: the host it was given, as the user the
// program asked for.
type Scope struct {
	TaskID string
	Op     string
	Host   *fleet.Host // nil unless the operation is on a host
	Become string      // the user to become; empty: the login user
	Key    string      // of the call: the same when a resumed run repeats it
	Again  bool        // the call may have been made before, and is to be found
}

// Operation is an operation of a plugin, its schemas read and checked.
type Operation struct {
	// Desc is the operation as the manifest declares it.
	Desc *pluginv1.Operation
	// Plugin is the name of the plugin that exports it.
	Plugin string

	provider Provider
	in, out  *RecordType
	timeout  time.Duration
	files    []string // inputs that name a file of the project
}

// Name is namespace.name, or the name alone for approve, which no plugin has.
func (o *Operation) Name() string {
	if o.Desc.GetNamespace() == "" {
		return o.Desc.GetName()
	}
	return o.Desc.GetNamespace() + "." + o.Desc.GetName()
}

// Field describes a field of an operation, for display.
type Field struct{ Name, Type, Default, Doc string }

// Inputs describes the arguments of the operation; the type of one that may
// be left out, with no default, is optional[...].
func (o *Operation) Inputs() []Field { return describe(o.in, o.Desc.GetInput()) }

// Outputs describes the fields of Result.out.
func (o *Operation) Outputs() []Field { return describe(o.out, o.Desc.GetOutput()) }

// describe is the fields of a record for the documentation of an operation. s
// is the schema that rt was made from, where the texts are.
func describe(rt *RecordType, s *pluginv1.Schema) []Field {
	out := make([]Field, len(rt.fields))
	for i, n := range rt.fields {
		out[i] = Field{Name: n, Type: spell(rt.types[n]), Doc: s.GetFields()[i].GetDoc()}
		if d := rt.defaults[n]; d != nil {
			out[i].Default = d.String()
		}
	}
	return out
}

// spell is Type.String with the fields of records, whose names mean nothing
// to a reader.
func spell(t *Type) string {
	switch t.kind {
	case "list", "optional":
		return t.kind + "[" + spell(t.elem) + "]"
	case "map":
		return "map[string," + spell(t.elem) + "]"
	case "record":
		fs := make([]string, len(t.record.fields))
		for i, f := range t.record.fields {
			fs[i] = f + ": " + spell(t.record.types[f])
		}
		return "record{" + strings.Join(fs, ", ") + "}"
	}
	return t.String()
}

// Registry maps namespace.name to the operations of the running plugins.
type Registry struct {
	namespaces map[string]map[string]*Operation
	backends   map[string]string // secret backend -> plugin
	signers    map[string]string // backend that signs SSH certificates -> plugin
}

// NewRegistry reads and checks the manifests of the plugins. A namespace
// comes from one plugin only.
func NewRegistry(providers ...Provider) (*Registry, error) {
	r := &Registry{namespaces: map[string]map[string]*Operation{}, backends: map[string]string{}, signers: map[string]string{}}
	for _, p := range providers {
		m := p.Manifest()
		for _, s := range []struct {
			what  string
			names []string
			to    map[string]string
		}{{"secret", m.GetSecretBackends(), r.backends}, {"certificate", m.GetCertificateBackends(), r.signers}} {
			for _, b := range s.names {
				if err := secret.CheckBackend(b); err != nil {
					return nil, fmt.Errorf("plugin %s: %w", m.GetName(), err)
				}
				if other, ok := s.to[b]; ok {
					return nil, fmt.Errorf("%s backend %s is provided by two plugins, %s and %s", s.what, b, other, m.GetName())
				}
				s.to[b] = m.GetName()
			}
		}
		ops, err := operationsOf(m)
		if err != nil {
			return nil, fmt.Errorf("plugin %s: %w", m.GetName(), err)
		}
		for ns, byName := range ops {
			for _, o := range byName {
				o.provider = p
				if other := r.namespaces[ns]; other != nil {
					for _, x := range other {
						return nil, fmt.Errorf("namespace %s is provided by two plugins, %s and %s", ns, x.Plugin, o.Plugin)
					}
				}
			}
		}
		maps.Copy(r.namespaces, ops)
	}
	return r, nil
}

// SecretBackends maps each backend of secrets the plugins serve to its plugin.
func (r *Registry) SecretBackends() map[string]string { return maps.Clone(r.backends) }

// CertificateBackends maps each backend that signs SSH certificates to its
// plugin.
func (r *Registry) CertificateBackends() map[string]string { return maps.Clone(r.signers) }

// operationsOf reads a manifest, which is untrusted.
func operationsOf(m *pluginv1.Manifest) (map[string]map[string]*Operation, error) {
	out := map[string]map[string]*Operation{}
	for _, d := range m.GetOperations() {
		o := &Operation{Desc: d, Plugin: m.GetName()}
		ns, n := d.GetNamespace(), d.GetName()
		if !identifier(ns) || !identifier(n) {
			return nil, fmt.Errorf("invalid operation name %q", o.Name())
		}
		if out[ns][n] != nil {
			return nil, fmt.Errorf("%s: declared twice", o.Name())
		}
		connect := d.GetKind() == pluginv1.OperationKind_OPERATION_KIND_CONNECT
		switch d.GetKind() {
		case pluginv1.OperationKind_OPERATION_KIND_TARGET, pluginv1.OperationKind_OPERATION_KIND_API,
			pluginv1.OperationKind_OPERATION_KIND_LOCAL, pluginv1.OperationKind_OPERATION_KIND_CONNECT:
		default:
			return nil, fmt.Errorf("%s: unknown kind %s", o.Name(), d.GetKind())
		}
		if connect != (n == "connect") {
			return nil, fmt.Errorf("%s: connect is the name, and the only one, of the operation that makes endpoints", o.Name())
		}
		effect, onHost := d.GetEffect(), d.GetKind() == pluginv1.OperationKind_OPERATION_KIND_TARGET
		switch {
		case pluginv1.Effect_name[int32(effect)] == "":
			return nil, fmt.Errorf("%s: unknown effect %d", o.Name(), effect)
		case d.GetFusedCheck() && effect != pluginv1.Effect_EFFECT_ENSURES:
			return nil, fmt.Errorf("%s: fused_check is for operations that ensure", o.Name())
		case d.GetClaimed() && effect == pluginv1.Effect_EFFECT_ACTS:
			return nil, fmt.Errorf("%s: claimed is for operations that ensure or read", o.Name())
		case d.GetChangesController() && (!onHost || effect == pluginv1.Effect_EFFECT_READS):
			return nil, fmt.Errorf("%s: changes_controller is for operations on hosts that change something", o.Name())
		case d.GetFoundAgain() != "" && (effect != pluginv1.Effect_EFFECT_ACTS || !hasFlag(d, d.GetFoundAgain())):
			return nil, fmt.Errorf("%s: found_again is a bool argument of an operation that acts", o.Name())
		}
		if d.GetKind() != pluginv1.OperationKind_OPERATION_KIND_TARGET && (d.GetRequiresBecome() || d.GetHostConcurrent()) {
			return nil, fmt.Errorf("%s: requires_become and host_concurrent are for operations on hosts", o.Name())
		}
		var err error
		if s := d.GetDefaultTimeout(); s != "" {
			if o.timeout, err = ParseDuration(s); err != nil {
				return nil, fmt.Errorf("%s: default timeout: %w", o.Name(), err)
			}
		}
		if o.in, err = schemaFrom(d.GetInput(), o.Name(), false, 0); err != nil {
			return nil, err
		}
		for _, f := range d.GetInput().GetFields() {
			if f.GetProjectFile() {
				o.files = append(o.files, f.GetName())
			}
		}
		if o.out, err = schemaFrom(d.GetOutput(), o.Name(), true, 0); err != nil {
			return nil, fmt.Errorf("output: %w", err)
		}
		if out[ns] == nil {
			out[ns] = map[string]*Operation{}
		}
		out[ns][n] = o
	}
	for ns, ops := range out {
		for _, o := range ops {
			if o.Desc.GetKind() == pluginv1.OperationKind_OPERATION_KIND_API && ops["connect"] == nil {
				return nil, fmt.Errorf("%s: an API operation, but %s.connect is missing", o.Name(), ns)
			}
		}
	}
	for what, s := range map[string]*pluginv1.Schema{"config": m.GetConfig(), "fleet": m.GetFleet()} {
		if _, err := schemaFrom(s, what, false, 0); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Operations lists every operation, by name.
func (r *Registry) Operations() []*Operation {
	var out []*Operation
	for _, ops := range r.namespaces {
		out = append(out, slices.Collect(maps.Values(ops))...)
	}
	slices.SortFunc(out, func(a, b *Operation) int { return strings.Compare(a.Name(), b.Name()) })
	return out
}

// Operation returns namespace.name, nil if no plugin has it.
func (r *Registry) Operation(name string) *Operation {
	ns, n, _ := strings.Cut(name, ".")
	return r.namespaces[ns][n]
}

// PluginOf names the plugin that provides the operation namespace ns, "" if
// none does.
func (r *Registry) PluginOf(ns string) string {
	for _, o := range r.namespaces[ns] {
		return o.Plugin // all of one plugin
	}
	return ""
}

// Ops is what load("@op//ns", "ns") gives: a module of the operations.
func (r *Registry) Ops(ns string) (starlark.StringDict, error) {
	ops := r.namespaces[ns]
	if ops == nil {
		known := slices.Sorted(maps.Keys(r.namespaces))
		return nil, errors.New("no plugin provides the namespace (there are: " + strings.Join(known, ", ") + ")")
	}
	members := starlark.StringDict{}
	for n, o := range ops {
		members[n] = starlark.NewBuiltin(o.Name(), o.call)
	}
	return starlark.StringDict{ns: &starlarkstruct.Module{Name: ns, Members: members}}, nil
}

// hasFlag says whether an operation has a bool argument of that name.
func hasFlag(d *pluginv1.Operation, name string) bool {
	return slices.ContainsFunc(d.GetInput().GetFields(), func(f *pluginv1.Field) bool {
		return f.GetName() == name && f.GetType().GetKind() == pluginv1.Kind_KIND_BOOL
	})
}

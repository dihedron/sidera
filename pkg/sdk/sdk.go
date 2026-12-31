// Package sdk is the Go SDK for sidera plugins (spec §9). A plugin
// declares its operations as values whose inputs and outputs are structs; the
// SDK derives the schemas from the struct tags, converts values and secrets,
// and serves the protocol.
//
//	type PackageIn struct {
//		Name  string `sidera:"name,required" doc:"package to manage"`
//		State string `sidera:"state,enum=present|absent,default=present"`
//	}
//
//	func main() {
//		sdk.Serve(&sdk.Plugin{Name: "pkg", Version: "1.0.0", Sidera: "[0.13.0,)", Namespaces: []sdk.Namespace{{
//			Name:       "pkg",
//			Operations: []sdk.Operation{sdk.TargetOp[PackageIn, PackageOut]{Name: "package", ...}},
//		}}})
//	}
//
// Plugins never hold a connection to a host: target operations act on it
// through Host, whose methods call back into the engine.
package sdk

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"google.golang.org/grpc/status"

	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

// Plugin is what a plugin exports.
type Plugin struct {
	Name    string
	Version string // MAJOR.MINOR.PATCH
	// Sidera is the range of sidera versions the plugin works with, such as
	// "[0.13.0,)" or "[0.13.0,0.15.0)" (.specs/sidera-versions.md §2). It
	// is required: sidera refuses a plugin that does not fit, before it
	// sends its settings.
	Sidera string
	Doc    string
	// Config receives the plugin's settings, if it has any.
	Config Configurer
	// Fleet lists hosts, if the plugin is a fleet source.
	Fleet FleetLister
	// Secrets resolves secret references, if the plugin is a secret source.
	Secrets SecretSource
	// Certificates signs SSH certificates, if the plugin can.
	Certificates CertificateSource
	// Channels are the kinds of channels that the plugin sends notices of
	// "sidera serve" through, if there are any. Such a plugin has no required
	// setting of its own: a server gives settings to channels only.
	Channels   []Channel
	Namespaces []Namespace
}

// SecretSource resolves the references of its backends, such as
// vault:kv/db#password (.specs/sidera-secret-sources.md). The engine alone
// calls it. An error must never hold a value; use Errorf with the kinds
// not_found, permission, unavailable and invalid_argument. A source that
// also has a method Close(context.Context) error, such as one holding a
// login token to revoke, has it called when the plugin shuts down.
type SecretSource interface {
	// Backends are the names it serves: lowercase letters and digits, from
	// a letter, at most 16, and never env or file.
	Backends() []string
	// Resolve returns the value location names, at most MaxSecret bytes,
	// and a lease to release at the end of the run ("" for none).
	Resolve(ctx context.Context, backend, location string) (value []byte, lease string, err error)
	// Release lets go of a run's leases; one released before is no error.
	Release(ctx context.Context, leases []string) error
}

// CertificateSource signs the SSH certificates that sidera signs in to hosts
// with (.specs/sidera-identity.md §2), as ssh.certificates in sidera.yaml asks
// for: vault:ssh/sign/deploy has the backend vault and the location
// ssh/sign/deploy. The engine alone calls it, and gives it no private key. The
// errors are as for a SecretSource, and one value may serve as both; a method
// Close is called on the one in Secrets, or on this one if there is none.
type CertificateSource interface {
	// Backends are the names it serves, as for a SecretSource.
	Backends() []string
	// Sign returns the certificate, as the line of a FILE-cert.pub. The engine
	// refuses one that is for another key, for other names, or good for longer
	// than was asked.
	Sign(ctx context.Context, r CertificateRequest) (certificate string, err error)
}

// CertificateRequest is what a CertificateSource is asked for.
type CertificateRequest struct {
	Backend, Location string
	PublicKey         string // a line as in authorized_keys
	Principal         string // the login user, and the only name to sign for
	TTL               time.Duration
	KeyID             string // what sshd logs; a store may put its own in place
	RunID             string
}

// MaxSecret caps a value a secret source returns.
const MaxSecret = 64 << 10

// Namespace groups operations: load("@op//name", "name").
type Namespace struct {
	Name string
	// Connect makes the endpoints the API operations of the namespace take.
	Connect    Connector
	Operations []Operation
}

// Plan is what Check found: whether a change is due, a description of it, and
// the output as far as it can be predicted (all of it without a change).
type Plan[Out any] struct {
	Changed bool
	Diff    string
	Out     Out
}

// Operation is a TargetOp, an APIOp or a LocalOp.
type Operation interface {
	build() (*operation, error)
}

// Connector is an Endpoint.
type Connector interface {
	connector() (*connector, error)
}

// Configurer is a Settings.
type Configurer interface {
	schema() (*pluginv1.Schema, error)
	configure(ctx context.Context, config *pluginv1.Map, secrets map[string][]byte) error
}

// FleetLister is an FleetList.
type FleetLister interface {
	schema() (*pluginv1.Schema, error)
	list(ctx context.Context, config *pluginv1.Map, secrets map[string][]byte) (*Fleet, error)
}

// Effect is what an operation does to the world, whether it is on a host, an
// API or the controller.
type Effect int

const (
	// Acts does its work at each call, which always counts as a change. It has
	// an Apply only.
	Acts Effect = iota
	// Ensures brings something to a state, and leaves it alone if it is there.
	// It has a Check, which finds out whether a change is due, and an Apply,
	// which makes it; or a Fused, which does both in one round trip, next to
	// the Check that check mode needs.
	Ensures
	// Reads changes nothing. It has a Check only, whose plan is never Changed.
	Reads
)

// TargetOp is an operation on a host.
type TargetOp[In, Out any] struct {
	// Doc is for who writes a course: a sentence that stands alone, then, after
	// an empty line, paragraphs and the sections "Fails:" and "Example:", whose
	// lines are indented by two spaces. The first sentence is enough for an
	// operation that needs no more.
	Name, Doc string
	Effect    Effect
	// Claimed says that it runs a script of the course, so that its Effect is
	// the word of the course's author.
	Claimed bool
	// ChangesController says that what it changes is on the controller.
	ChangesController bool
	// HostConcurrent lets it run on a host next to another operation.
	HostConcurrent bool
	RequiresBecome bool
	// FoundAgain names a bool argument of an operation that acts. With it, a
	// call that was cut short is made again when the run is resumed, and must
	// find what it had begun: see Ctx.Again.
	FoundAgain string
	Timeout    time.Duration // 0: the engine's default
	Check      func(ctx Ctx, h Host, in In) (Plan[Out], error)
	Apply      func(ctx Ctx, h Host, in In, p Plan[Out]) (Out, error)
	Fused      func(ctx Ctx, h Host, in In) (Plan[Out], error)
}

// build makes the operation that the provider serves.
func (o TargetOp[In, Out]) build() (*operation, error) {
	return build(&pluginv1.Operation{
		Name: o.Name, Doc: o.Doc, Kind: pluginv1.OperationKind_OPERATION_KIND_TARGET,
		Effect: pluginv1.Effect(o.Effect), Claimed: o.Claimed, ChangesController: o.ChangesController, //nolint:gosec // the registry checks it
		HostConcurrent: o.HostConcurrent, RequiresBecome: o.RequiresBecome, FoundAgain: o.FoundAgain,
	}, o.Timeout, o.Check, o.Apply, o.Fused)
}

// APIOp is an operation on an endpoint; S is the session type its
// namespace's Endpoint makes.
type APIOp[S, In, Out any] struct {
	Name, Doc string
	Effect    Effect
	Claimed   bool // as in TargetOp
	// FoundAgain is as in TargetOp: for a service that takes an idempotency
	// token, which is Ctx.Key.
	FoundAgain string
	Timeout    time.Duration
	Check      func(ctx Ctx, session S, in In) (Plan[Out], error)
	Apply      func(ctx Ctx, session S, in In, p Plan[Out]) (Out, error)
	Fused      func(ctx Ctx, session S, in In) (Plan[Out], error)
}

// build makes the operation that the provider serves.
func (o APIOp[S, In, Out]) build() (*operation, error) {
	return build(&pluginv1.Operation{
		Name: o.Name, Doc: o.Doc, Kind: pluginv1.OperationKind_OPERATION_KIND_API, Effect: pluginv1.Effect(o.Effect), Claimed: o.Claimed, FoundAgain: o.FoundAgain, //nolint:gosec // the registry checks it
	}, o.Timeout, o.Check, o.Apply, o.Fused)
}

// LocalOp is an operation inside the plugin, on the controller.
type LocalOp[In, Out any] struct {
	Name, Doc string
	Effect    Effect
	Timeout   time.Duration
	Check     func(ctx Ctx, in In) (Plan[Out], error)
	Apply     func(ctx Ctx, in In, p Plan[Out]) (Out, error)
}

// build makes the operation that the provider serves. A local operation has
// no target: its functions are wrapped to take an empty one.
func (o LocalOp[In, Out]) build() (*operation, error) {
	var (
		check func(Ctx, struct{}, In) (Plan[Out], error)
		apply func(Ctx, struct{}, In, Plan[Out]) (Out, error)
	)
	if o.Check != nil {
		check = func(ctx Ctx, _ struct{}, in In) (Plan[Out], error) { return o.Check(ctx, in) }
	}
	if o.Apply != nil {
		apply = func(ctx Ctx, _ struct{}, in In, p Plan[Out]) (Out, error) { return o.Apply(ctx, in, p) }
	}
	return build(&pluginv1.Operation{
		Name: o.Name, Doc: o.Doc, Kind: pluginv1.OperationKind_OPERATION_KIND_LOCAL, Effect: pluginv1.Effect(o.Effect), //nolint:gosec // the registry checks it
	}, o.Timeout, check, apply, nil)
}

// operation is an Operation ready to serve.
type operation struct {
	desc  *pluginv1.Operation
	check func(ctx Ctx, target any, req *pluginv1.CallRequest) (*pluginv1.CallResponse, error)
	apply func(ctx Ctx, target any, req *pluginv1.CallRequest) (*pluginv1.CallResponse, error)
}

// build turns the typed functions of an operation into ones that take and
// give messages. T is what the operation works on: a host, a connected
// client, or nothing. It checks that the functions fit the effect that the
// operation declares. Without a Check, the answer to a check is that there
// will be a change.
func build[T, In, Out any](desc *pluginv1.Operation, timeout time.Duration,
	check func(Ctx, T, In) (Plan[Out], error),
	apply func(Ctx, T, In, Plan[Out]) (Out, error),
	fused func(Ctx, T, In) (Plan[Out], error),
) (*operation, error) {
	switch {
	case desc.Effect != pluginv1.Effect_EFFECT_ACTS && check == nil:
		return nil, errors.New("an operation that ensures or reads needs a Check")
	case desc.Effect == pluginv1.Effect_EFFECT_READS:
		if apply != nil || fused != nil {
			return nil, errors.New("an operation that reads has a Check only")
		}
	case fused != nil && (apply != nil || desc.Effect != pluginv1.Effect_EFFECT_ENSURES):
		return nil, errors.New("a Fused operation ensures and has no Apply")
	case fused == nil && apply == nil:
		return nil, errors.New("no Apply")
	}
	var err error
	if desc.Input, err = schemaOf[In](false); err != nil {
		return nil, fmt.Errorf("input: %w", err)
	}
	if desc.Output, err = schemaOf[Out](true); err != nil {
		return nil, fmt.Errorf("output: %w", err)
	}
	desc.FusedCheck = fused != nil
	if timeout > 0 {
		desc.DefaultTimeout = timeout.String()
	}

	// respond encodes a plan; predicted leaves out what Check cannot know.
	respond := func(p Plan[Out], predicted bool) (*pluginv1.CallResponse, error) {
		m, secrets, err := encode(p.Out, predicted)
		if err != nil {
			return nil, fmt.Errorf("output: %w", err)
		}
		return &pluginv1.CallResponse{Changed: p.Changed, Diff: p.Diff, Output: m, Secrets: secrets}, nil
	}
	target := func(v any) (T, error) {
		t, ok := v.(T)
		if !ok {
			return t, fmt.Errorf("the namespace's endpoints hold a %T, the operation wants a %T", v, t)
		}
		return t, nil
	}
	o := &operation{desc: desc}
	o.check = func(ctx Ctx, v any, req *pluginv1.CallRequest) (*pluginv1.CallResponse, error) {
		if check == nil {
			return &pluginv1.CallResponse{Changed: true}, nil
		}
		t, err := target(v)
		if err != nil {
			return nil, err
		}
		in, err := decode[In](req.GetArgs(), req.GetSecrets())
		if err != nil {
			return nil, err
		}
		p, err := check(ctx, t, in)
		if err != nil {
			return nil, err
		}
		return respond(p, p.Changed)
	}
	o.apply = func(ctx Ctx, v any, req *pluginv1.CallRequest) (*pluginv1.CallResponse, error) {
		if apply == nil && fused == nil {
			return nil, errors.New("an operation that reads was applied")
		}
		t, err := target(v)
		if err != nil {
			return nil, err
		}
		in, err := decode[In](req.GetArgs(), req.GetSecrets())
		if err != nil {
			return nil, err
		}
		if fused != nil {
			p, err := fused(ctx, t, in)
			if err != nil {
				return nil, err
			}
			return respond(p, false)
		}
		p := Plan[Out]{Changed: true}
		if pl := req.GetPlan(); pl != nil {
			if p.Out, err = decode[Out](pl.GetOutput(), pl.GetSecrets()); err != nil {
				return nil, fmt.Errorf("plan: %w", err)
			}
			p.Changed, p.Diff = pl.GetChanged(), pl.GetDiff()
		}
		out, err := apply(ctx, t, in, p)
		if err != nil {
			return nil, err
		}
		return respond(Plan[Out]{Changed: true, Diff: p.Diff, Out: out}, false)
	}
	return o, nil
}

// Endpoint makes the endpoints of a namespace: Connect authenticates and
// returns the session that its API operations share.
type Endpoint[S, In any] struct {
	Doc        string
	Connect    func(ctx context.Context, in In) (S, error)
	Disconnect func(ctx context.Context, session S) error // optional
}

type connector struct {
	desc       *pluginv1.Operation
	connect    func(context.Context, *pluginv1.Map, map[string][]byte) (any, error)
	disconnect func(context.Context, any) error
}

// connector makes the connect operation of a namespace. Disconnect is
// optional.
func (e Endpoint[S, In]) connector() (*connector, error) {
	if e.Connect == nil {
		return nil, errors.New("no Connect")
	}
	in, err := schemaOf[In](false)
	if err != nil {
		return nil, fmt.Errorf("input: %w", err)
	}
	return &connector{
		desc: &pluginv1.Operation{Name: "connect", Doc: e.Doc, Kind: pluginv1.OperationKind_OPERATION_KIND_CONNECT, Input: in},
		connect: func(ctx context.Context, m *pluginv1.Map, secrets map[string][]byte) (any, error) {
			in, err := decode[In](m, secrets)
			if err != nil {
				return nil, err
			}
			return e.Connect(ctx, in)
		},
		disconnect: func(ctx context.Context, s any) error {
			if e.Disconnect == nil {
				return nil
			}
			return e.Disconnect(ctx, s.(S)) // made by e.Connect
		},
	}, nil
}

// Settings receives a plugin's settings, once, before anything else.
type Settings[In any] func(ctx context.Context, in In) error

func (Settings[In]) schema() (*pluginv1.Schema, error) { return schemaOf[In](false) }

// configure reads the settings of the plugin into In and passes them on.
func (f Settings[In]) configure(ctx context.Context, m *pluginv1.Map, secrets map[string][]byte) error {
	in, err := decode[In](m, secrets)
	if err != nil {
		return err
	}
	return f(ctx, in)
}

// FleetList lists hosts, given the settings of the source.
type FleetList[In any] func(ctx context.Context, in In) (*Fleet, error)

func (FleetList[In]) schema() (*pluginv1.Schema, error) { return schemaOf[In](false) }

// list reads the settings of the fleet source into In and passes them on.
func (f FleetList[In]) list(ctx context.Context, m *pluginv1.Map, secrets map[string][]byte) (*Fleet, error) {
	in, err := decode[In](m, secrets)
	if err != nil {
		return nil, err
	}
	return f(ctx, in)
}

// Fleet is what a fleet source found.
type Fleet struct {
	Groups []FleetGroup
	Hosts  []FleetHost
}

// FleetGroup is a group and its variables: plain data (nil, bool, int64,
// float64, string, []any, map[string]any).
type FleetGroup struct {
	Name string
	Vars map[string]any
}

// FleetHost is a host; Vars as for FleetGroup. HostKeys, when set, are
// the only keys the host may present (spec §5): public keys in the format
// of authorized_keys, one per line, which the source read through a
// channel other than the network SSH uses, such as a hypervisor's API.
// Unreachable, when set, says why the source has no address for the host,
// such as an instance still starting: the host is in the fleet, but sidera
// never dials it, and each operation on it fails as unreachable. Address
// is empty then.
//
// Jump is the name of a host of the fleet, from any source. Password,
// BecomePassword and SSHKey, the private key to log in with, are references
// to secrets, such as
// "vault:kv/hosts/web-01#password", and never values: the project lists the
// prefixes that it accepts from the source, and any other fails the listing.
type FleetHost struct {
	Name, Address, User, Become string
	Port                        int32
	Groups                      []string
	Vars                        map[string]any
	HostKeys                    string
	Unreachable                 string
	Jump                        string
	Password, BecomePassword    string
	SSHKey                      string
}

// Error is a failure with a kind the program can tell apart, such as
// "missing_tool"; a plain error has the kind "error".
type Error struct {
	Kind    string
	Message string
}

func (e *Error) Error() string { return e.Message }

// Errorf makes an Error.
func Errorf(kind, format string, args ...any) error {
	return &Error{Kind: kind, Message: fmt.Sprintf(format, args...)}
}

// wire turns an operation's error into its message.
func wire(err error) *pluginv1.Error {
	var e *Error
	if errors.As(err, &e) {
		return &pluginv1.Error{Kind: e.Kind, Message: err.Error()}
	}
	return &pluginv1.Error{Message: err.Error()}
}

// FromStatus recovers the Error the engine attached to a gRPC status, so that
// its kind survives the way through a plugin.
func FromStatus(err error) error {
	if err == nil {
		return nil
	}
	s, ok := status.FromError(err)
	if !ok {
		return err
	}
	for _, d := range s.Details() {
		if e, ok := d.(*pluginv1.Error); ok {
			return &Error{Kind: e.GetKind(), Message: e.GetMessage()}
		}
	}
	return errors.New(s.Message())
}

// Ctx is the context of one call, with a way to report on it.
type Ctx struct {
	context.Context
	handle string
	key    string
	again  bool
	events pluginv1.EventsClient
}

// Key is the same when a resumed run repeats the call, and no other call has
// it: 32 characters, 0-9 and a-f, that nobody can guess. It names what a
// repeated call must find again, or is the idempotency token of a service.
func (c Ctx) Key() string { return c.key }

// Again says that a call with this Key may have been made before, by a part of
// the run that was cut short. An operation with FoundAgain then finds what that
// call began and goes on with it. If it cannot, it answers with an error of
// kind "lost", and a person decides; it never begins again by itself.
func (c Ctx) Again() bool { return c.again }

// Debug, Info, Warn and Progress add an event to the run's stream; fields
// are name, value pairs. Never put a secret in them.
func (c Ctx) Debug(msg string, fields ...string) { c.emit(pluginv1.Level_LEVEL_DEBUG, msg, fields) }

// Info reports something worth knowing; see Debug.
func (c Ctx) Info(msg string, fields ...string) { c.emit(pluginv1.Level_LEVEL_INFO, msg, fields) }

// Warn reports a problem that does not stop the operation; see Debug.
func (c Ctx) Warn(msg string, fields ...string) { c.emit(pluginv1.Level_LEVEL_WARN, msg, fields) }

// Progress reports how far a long operation is; see Debug.
func (c Ctx) Progress(msg string, fields ...string) {
	c.emit(pluginv1.Level_LEVEL_PROGRESS, msg, fields)
}

// emit sends a log line to the engine; kv are names and values in turn, and a
// name without a value is dropped.
func (c Ctx) emit(l pluginv1.Level, msg string, kv []string) {
	fields := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		fields[kv[i]] = kv[i+1]
	}
	// an event that cannot be delivered does not fail the operation
	if _, err := c.events.Emit(c, &pluginv1.EmitRequest{Handle: c.handle, Level: l, Message: msg, Fields: fields}); err != nil {
		slog.Warn("cannot emit event", "err", err)
	}
}

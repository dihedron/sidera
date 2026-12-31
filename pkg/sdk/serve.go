package sdk

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"regexp"
	"slices"
	"sync"
	"time"

	goplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
	"github.com/dihedron/sidera/pkg/semver"
)

// Handshake is how the engine and a plugin recognise each other. The cookie
// is not a secret: it keeps people from running a plugin by hand.
var Handshake = goplugin.HandshakeConfig{
	ProtocolVersion:  1,
	MagicCookieKey:   "SIDERA_PLUGIN",
	MagicCookieValue: "agentless",
}

const (
	// PluginKey names the one go-plugin plugin a binary serves.
	PluginKey = "sidera"
	// MaxMessage caps one message of the protocol, such as a call with its
	// arguments.
	MaxMessage = 64 << 20
)

// Serve runs the plugin; a plugin's main function calls it. It returns when
// the engine stops the plugin.
func Serve(p *Plugin) {
	pr, err := newProvider(p)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "plugin %s: %v\n", p.Name, err)
		os.Exit(1)
	}
	goplugin.Serve(&goplugin.ServeConfig{
		HandshakeConfig: Handshake,
		Plugins:         goplugin.PluginSet{PluginKey: &served{pr: pr}},
		GRPCServer: func(opts []grpc.ServerOption) *grpc.Server {
			return grpc.NewServer(append(opts, grpc.MaxRecvMsgSize(MaxMessage))...)
		},
	})
}

type served struct {
	goplugin.NetRPCUnsupportedPlugin
	pr *provider
}

// GRPCServer registers the services of the plugin; go-plugin calls it once.
func (s *served) GRPCServer(b *goplugin.GRPCBroker, srv *grpc.Server) error {
	s.pr.dial = func(id uint32) (grpc.ClientConnInterface, error) { return b.Dial(id) }
	s.pr.register(srv)
	return nil
}

func (s *served) GRPCClient(context.Context, *goplugin.GRPCBroker, *grpc.ClientConn) (any, error) {
	return nil, errors.New("the engine has its own client")
}

// InProcess serves p over memory instead of a child process: the same
// messages, for the plugin embedded in the engine and for tests. stop
// releases it.
func InProcess(p *Plugin, ex pluginv1.ExecutorServer, ev pluginv1.EventsServer) (conn *grpc.ClientConn, stop func(), err error) {
	pr, err := newProvider(p)
	if err != nil {
		return nil, nil, fmt.Errorf("plugin %s: %w", p.Name, err)
	}
	back, stopBack, err := pipe(func(s *grpc.Server) {
		pluginv1.RegisterExecutorServer(s, ex)
		pluginv1.RegisterEventsServer(s, ev)
	})
	if err != nil {
		return nil, nil, err
	}
	pr.dial = func(uint32) (grpc.ClientConnInterface, error) { return back, nil }
	conn, stopConn, err := pipe(pr.register)
	if err != nil {
		stopBack()
		return nil, nil, err
	}
	return conn, func() { stopConn(); stopBack() }, nil
}

// pipe starts a gRPC server in memory and connects to it.
func pipe(register func(*grpc.Server)) (*grpc.ClientConn, func(), error) {
	l := bufconn.Listen(1 << 20)
	s := grpc.NewServer(grpc.MaxRecvMsgSize(MaxMessage))
	register(s)
	go func() { _ = s.Serve(l) }() // ends with Stop below; a broken pipe shows in the calls
	conn, err := grpc.NewClient("passthrough:///memory",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return l.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(MaxMessage)))
	if err != nil {
		s.Stop()
		return nil, nil, err
	}
	return conn, func() { _ = conn.Close(); s.Stop() }, nil
}

// provider serves a Plugin.
type provider struct {
	pluginv1.UnimplementedProviderServer
	pluginv1.UnimplementedFleetSourceServer
	pluginv1.UnimplementedSecretSourceServer
	pluginv1.UnimplementedCertificateSourceServer
	pluginv1.UnimplementedNotifierServer
	p          *Plugin
	manifest   *pluginv1.Manifest
	ops        map[string]*operation
	connectors map[string]*connector
	channels   map[string]sender
	dial       func(uint32) (grpc.ClientConnInterface, error)

	mu       sync.Mutex
	exec     pluginv1.ExecutorClient
	events   pluginv1.EventsClient
	sessions map[string]session // by endpoint ID
}

type session struct {
	c *connector
	v any
}

// newProvider builds the manifest and all the operations of the plugin, so
// that a mistake in any of them shows as soon as the plugin starts.
func newProvider(p *Plugin) (*provider, error) {
	pr := &provider{p: p, ops: map[string]*operation{}, connectors: map[string]*connector{}, channels: map[string]sender{}, sessions: map[string]session{}}
	pr.manifest = &pluginv1.Manifest{Name: p.Name, Version: p.Version, Sidera: p.Sidera, Doc: p.Doc}
	_, err := semver.ParseRange(p.Sidera)
	if err != nil {
		return nil, fmt.Errorf("the versions of sidera it works with (Plugin.Sidera): %w", err)
	}
	if p.Config != nil {
		if pr.manifest.Config, err = p.Config.schema(); err != nil {
			return nil, fmt.Errorf("config: %w", err)
		}
	}
	if p.Secrets != nil {
		if pr.manifest.SecretBackends, err = backends("secrets", p.Secrets.Backends()); err != nil {
			return nil, err
		}
	}
	if p.Certificates != nil {
		if pr.manifest.CertificateBackends, err = backends("certificates", p.Certificates.Backends()); err != nil {
			return nil, err
		}
	}
	if p.Fleet != nil {
		if pr.manifest.Fleet, err = p.Fleet.schema(); err != nil {
			return nil, fmt.Errorf("fleet: %w", err)
		}
	}
	for i, c := range p.Channels {
		desc, send, err := c.channel()
		if err != nil {
			return nil, fmt.Errorf("channel %d: %w", i+1, err)
		}
		if _, twice := pr.channels[desc.GetKind()]; twice {
			return nil, fmt.Errorf("channel %d: the kind %q is there twice", i+1, desc.GetKind())
		}
		pr.channels[desc.GetKind()] = send
		pr.manifest.Channels = append(pr.manifest.Channels, desc)
	}
	for _, ns := range p.Namespaces {
		if ns.Connect != nil {
			c, err := ns.Connect.connector()
			if err != nil {
				return nil, fmt.Errorf("%s.connect: %w", ns.Name, err)
			}
			c.desc.Namespace = ns.Name
			pr.connectors[ns.Name] = c
			pr.manifest.Operations = append(pr.manifest.Operations, c.desc)
		}
		for i, op := range ns.Operations {
			o, err := op.build()
			if err != nil {
				return nil, fmt.Errorf("%s: operation %d: %w", ns.Name, i+1, err)
			}
			o.desc.Namespace = ns.Name
			pr.ops[ns.Name+"."+o.desc.Name] = o
			pr.manifest.Operations = append(pr.manifest.Operations, o.desc)
		}
	}
	return pr, nil
}

// register adds the services to s: those for a fleet, for secrets, for
// certificates and for notices only if the plugin has them.
func (pr *provider) register(s *grpc.Server) {
	pluginv1.RegisterProviderServer(s, pr)
	if pr.p.Fleet != nil {
		pluginv1.RegisterFleetSourceServer(s, pr)
	}
	if pr.p.Secrets != nil {
		pluginv1.RegisterSecretSourceServer(s, pr)
	}
	if pr.p.Certificates != nil {
		pluginv1.RegisterCertificateSourceServer(s, pr)
	}
	if len(pr.p.Channels) > 0 {
		pluginv1.RegisterNotifierServer(s, pr)
	}
}

// backendName is the name of a backend of secrets or certificates.
var backendName = regexp.MustCompile(`^[a-z][a-z0-9]{0,15}$`)

// backends checks the names that a source of what, secrets or certificates,
// serves.
func backends(what string, names []string) ([]string, error) {
	if len(names) == 0 {
		return nil, fmt.Errorf("%s: a source serves at least one backend", what)
	}
	for i, b := range names {
		switch {
		case !backendName.MatchString(b):
			return nil, fmt.Errorf("%s: invalid backend %q: want %s", what, b, backendName)
		case b == "env" || b == "file" || b == "identity":
			return nil, fmt.Errorf("%s: backend %q is built in", what, b)
		case slices.Contains(names[:i], b):
			return nil, fmt.Errorf("%s: backend %q named twice", what, b)
		}
	}
	return slices.Clone(names), nil
}

// failure is err as a status whose details keep the kind of an Error.
func failure(err error) error {
	e := wire(err)
	s, derr := status.New(codes.Unknown, e.GetMessage()).WithDetails(e)
	if derr != nil {
		return status.Error(codes.Unknown, e.GetMessage())
	}
	return s.Err()
}

// Resolve serves SecretSource.Resolve.
func (pr *provider) Resolve(ctx context.Context, r *pluginv1.ResolveRequest) (_ *pluginv1.ResolveResponse, err error) {
	defer guard(&err)
	if !slices.Contains(pr.manifest.GetSecretBackends(), r.GetBackend()) {
		return nil, failure(Errorf("invalid_argument", "plugin %s does not serve the backend %q", pr.p.Name, r.GetBackend()))
	}
	v, lease, err := pr.p.Secrets.Resolve(ctx, r.GetBackend(), r.GetLocation())
	if err != nil {
		return nil, failure(err)
	}
	if len(v) > MaxSecret {
		return nil, failure(Errorf("invalid_argument", "the value is larger than %d bytes", MaxSecret))
	}
	return &pluginv1.ResolveResponse{Value: v, Lease: lease}, nil
}

// Release serves SecretSource.Release.
func (pr *provider) Release(ctx context.Context, r *pluginv1.ReleaseRequest) (_ *pluginv1.ReleaseResponse, err error) {
	defer guard(&err)
	if err := pr.p.Secrets.Release(ctx, r.GetLeases()); err != nil {
		return nil, failure(err)
	}
	return &pluginv1.ReleaseResponse{}, nil
}

// Sign serves CertificateSource.Sign.
func (pr *provider) Sign(ctx context.Context, r *pluginv1.SignRequest) (_ *pluginv1.SignResponse, err error) {
	defer guard(&err)
	if !slices.Contains(pr.manifest.GetCertificateBackends(), r.GetBackend()) {
		return nil, failure(Errorf("invalid_argument", "plugin %s signs no certificates for the backend %q", pr.p.Name, r.GetBackend()))
	}
	cert, err := pr.p.Certificates.Sign(ctx, CertificateRequest{
		Backend: r.GetBackend(), Location: r.GetLocation(), PublicKey: r.GetPublicKey(), Principal: r.GetPrincipal(),
		TTL: time.Duration(r.GetTtlSeconds()) * time.Second, KeyID: r.GetKeyId(), RunID: r.GetRunId(),
	})
	if err != nil {
		return nil, failure(err)
	}
	return &pluginv1.SignResponse{Certificate: cert}, nil
}

// guard turns a panic in plugin code into an error: one broken operation
// does not take the plugin down, or the engine with it when in-process.
func guard(err *error) {
	if r := recover(); r != nil {
		*err = status.Errorf(codes.Internal, "panic: %v", r)
	}
}

func (pr *provider) GetManifest(context.Context, *pluginv1.GetManifestRequest) (*pluginv1.Manifest, error) {
	return pr.manifest, nil
}

// Configure opens the way back to the engine, for scripts and events, and
// gives the plugin its settings. It comes before any other call.
func (pr *provider) Configure(ctx context.Context, r *pluginv1.ConfigureRequest) (_ *pluginv1.ConfigureResponse, err error) {
	defer guard(&err)
	conn, err := pr.dial(r.GetCallbackId())
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "cannot call the engine back: %v", err)
	}
	pr.mu.Lock()
	pr.exec, pr.events = pluginv1.NewExecutorClient(conn), pluginv1.NewEventsClient(conn)
	pr.mu.Unlock()
	if pr.p.Config != nil {
		if err := pr.p.Config.configure(ctx, r.GetConfig(), r.GetSecrets()); err != nil {
			return nil, status.Error(codes.InvalidArgument, err.Error())
		}
	}
	return &pluginv1.ConfigureResponse{}, nil
}

func (pr *provider) Check(ctx context.Context, r *pluginv1.CallRequest) (_ *pluginv1.CallResponse, err error) {
	defer guard(&err)
	return pr.call(ctx, r, func(o *operation) callFunc { return o.check })
}

func (pr *provider) Apply(ctx context.Context, r *pluginv1.CallRequest) (_ *pluginv1.CallResponse, err error) {
	defer guard(&err)
	return pr.call(ctx, r, func(o *operation) callFunc { return o.apply })
}

type callFunc = func(Ctx, any, *pluginv1.CallRequest) (*pluginv1.CallResponse, error)

// call runs the check or the apply of an operation, as pick chooses, on its
// host or on its endpoint. An error of the operation travels inside the
// answer, with its kind; an error of the call itself is one of a wrong
// request or of a deadline that passed.
func (pr *provider) call(ctx context.Context, r *pluginv1.CallRequest, pick func(*operation) callFunc) (*pluginv1.CallResponse, error) {
	o, ok := pr.ops[r.GetOperation()]
	if !ok {
		return nil, status.Errorf(codes.NotFound, "no operation %q", r.GetOperation())
	}
	pr.mu.Lock()
	exec, events := pr.exec, pr.events
	s, open := pr.sessions[r.GetEndpointId()]
	pr.mu.Unlock()
	if events == nil {
		return nil, status.Error(codes.FailedPrecondition, "not configured")
	}
	var target any = struct{}{}
	switch o.desc.GetKind() {
	case pluginv1.OperationKind_OPERATION_KIND_TARGET:
		target = Host{Name: r.GetHost(), handle: r.GetHandle(), exec: exec}
	case pluginv1.OperationKind_OPERATION_KIND_API:
		if !open {
			return nil, status.Errorf(codes.FailedPrecondition, "endpoint %q is not connected", r.GetEndpointId())
		}
		target = s.v
	}
	rec := &recording{handle: r.GetHandle(), events: events}
	resp, err := pick(o)(Ctx{Context: context.WithValue(ctx, recordingKey{}, rec), handle: r.GetHandle(), key: r.GetKey(), again: r.GetAgain(), events: events}, target, r)
	if lost := rec.finish(); err == nil && lost != nil {
		err = lost
	}
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return nil, late(err)
		}
		return &pluginv1.CallResponse{Error: wire(err)}, nil
	}
	return resp, nil
}

// late reports what failed once the deadline had passed. It is a timeout to the
// engine, whose own timer may fire a moment later, and no answer of the plugin.
func late(err error) error { return status.Error(codes.DeadlineExceeded, err.Error()) }

// Connect opens an endpoint and keeps what the plugin made of it, under the
// ID that the engine chose.
func (pr *provider) Connect(ctx context.Context, r *pluginv1.ConnectRequest) (_ *pluginv1.ConnectResponse, err error) {
	defer guard(&err)
	c, ok := pr.connectors[r.GetNamespace()]
	if !ok {
		return nil, status.Errorf(codes.NotFound, "namespace %q has no endpoints", r.GetNamespace())
	}
	v, err := c.connect(ctx, r.GetConfig(), r.GetSecrets())
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return nil, late(err)
		}
		return &pluginv1.ConnectResponse{Error: wire(err)}, nil
	}
	pr.mu.Lock()
	defer pr.mu.Unlock()
	pr.sessions[r.GetEndpointId()] = session{c: c, v: v}
	return &pluginv1.ConnectResponse{}, nil
}

// Disconnect closes an endpoint. One that is not open is no error.
func (pr *provider) Disconnect(ctx context.Context, r *pluginv1.DisconnectRequest) (_ *pluginv1.DisconnectResponse, err error) {
	defer guard(&err)
	pr.mu.Lock()
	s, ok := pr.sessions[r.GetEndpointId()]
	delete(pr.sessions, r.GetEndpointId())
	pr.mu.Unlock()
	if ok {
		if err := s.c.disconnect(ctx, s.v); err != nil {
			return nil, status.Error(codes.Unknown, err.Error())
		}
	}
	return &pluginv1.DisconnectResponse{}, nil
}

// Shutdown closes all the endpoints that are still open, and the source of
// secrets, or the one of certificates if there is no other, if it can be closed.
func (pr *provider) Shutdown(ctx context.Context, _ *pluginv1.ShutdownRequest) (*pluginv1.ShutdownResponse, error) {
	pr.mu.Lock()
	var ids []string
	for id := range pr.sessions {
		ids = append(ids, id)
	}
	pr.mu.Unlock()
	var errs []error
	for _, id := range ids {
		_, err := pr.Disconnect(ctx, &pluginv1.DisconnectRequest{EndpointId: id})
		errs = append(errs, err)
	}
	var source any = pr.p.Secrets
	if pr.p.Secrets == nil {
		source = pr.p.Certificates
	}
	if c, ok := source.(interface{ Close(context.Context) error }); ok {
		errs = append(errs, c.Close(ctx))
	}
	return &pluginv1.ShutdownResponse{}, errors.Join(errs...)
}

// List asks the plugin for its fleet, and turns the variables of hosts and
// groups into plain values.
func (pr *provider) List(ctx context.Context, r *pluginv1.ListRequest) (_ *pluginv1.ListResponse, err error) {
	defer guard(&err)
	inv, err := pr.p.Fleet.list(ctx, r.GetConfig(), r.GetSecrets())
	if err != nil {
		return nil, status.Error(codes.Unknown, err.Error())
	}
	if inv == nil {
		return &pluginv1.ListResponse{}, nil
	}
	out := &pluginv1.ListResponse{}
	vars := func(m map[string]any, at string) (*pluginv1.Map, error) {
		v, err := plain(m, at+" vars", 0)
		return v.GetMap(), err
	}
	for _, g := range inv.Groups {
		m, err := vars(g.Vars, "group "+g.Name)
		if err != nil {
			return nil, status.Error(codes.Internal, err.Error())
		}
		out.Groups = append(out.Groups, &pluginv1.Group{Name: g.Name, Vars: m})
	}
	for _, h := range inv.Hosts {
		m, err := vars(h.Vars, "host "+h.Name)
		if err != nil {
			return nil, status.Error(codes.Internal, err.Error())
		}
		out.Hosts = append(out.Hosts, &pluginv1.Host{Name: h.Name, Address: h.Address, Port: h.Port, User: h.User, Become: h.Become, Groups: h.Groups, Vars: m, HostKeys: h.HostKeys, Unreachable: h.Unreachable,
			Jump: h.Jump, Password: h.Password, BecomePassword: h.BecomePassword, SshKey: h.SSHKey})
	}
	return out, nil
}

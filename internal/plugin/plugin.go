// Package plugin runs the plugins of a project (spec §9): the one embedded in
// the binary, over memory, and those sidera.lock pins, as child
// processes whose binary must match its hash. It serves the Executor and
// Events callbacks, through which alone a plugin reaches a host.
package plugin

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/go-hclog"
	goplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/dihedron/sidera/internal/config"
	"github.com/dihedron/sidera/internal/event"
	"github.com/dihedron/sidera/internal/fleet"
	"github.com/dihedron/sidera/internal/lang"
	"github.com/dihedron/sidera/internal/redact"
	"github.com/dihedron/sidera/internal/secret"
	"github.com/dihedron/sidera/internal/std"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
	"github.com/dihedron/sidera/pkg/sdk"
)

const (
	startTimeout = 30 * time.Second // of a plugin: start, manifest and settings
	stopTimeout  = 5 * time.Second
	// finishTimeout bounds what plugins left for the end of the run.
	finishTimeout = time.Minute
	// stderrTail is how much of a plugin's stderr a failed start shows.
	stderrTail = 2 << 10
	// maxUnreachable bounds the reason a fleet source gives for a host it
	// cannot reach: it goes into every error on that host.
	maxUnreachable = 512
)

// Options configure the plugins of a run.
type Options struct {
	Root      string      // the project root, with the lockfile
	DataDir   string      // where plugins are installed; default DataDir()
	RunID     string      // empty outside a run
	RunDir    string      // the run record's directory, for what operations fetch
	Events    lang.Events // may be nil
	Transport Transport   // nil: hosts cannot be reached
	// Redactor has the secrets of the run, as that of Events. The requests that
	// a plugin reports need it before they are encoded, as the events mask only
	// a secret that is there as it is.
	Redactor *redact.Redactor
	// Config holds the settings of the plugins; nil: none.
	Config *config.Config
	// Secret resolves a secret of the settings and registers the value with
	// the redactor.
	Secret func(context.Context, secret.Ref) ([]byte, error)
	// Manifests starts the plugins only as far as their manifests: without
	// settings, they describe their operations but run none.
	Manifests bool
	// Configure names the plugins configured all the same with Manifests:
	// course test reads the project through std.
	Configure []string
	// Check compares what is about to run with the versions of the plugins,
	// before any of them gets its settings (.specs/sidera-versions.md §4).
	Check func(lang.Versions) error
	// AnyVersion starts plugins that do not work with this sidera too, to
	// show them.
	AnyVersion bool
	// Warn hears that versions cannot be compared, as this sidera has none.
	Warn func(msg string)
}

// Set is the running plugins and the registry of their operations.
type Set struct {
	*lang.Registry
	o       Options
	plugins []*Plugin
	leave   bool
}

// Open starts the embedded plugin and every plugin the lockfile pins.
func Open(ctx context.Context, o Options) (_ *Set, err error) {
	lock, err := ReadLock(o.Root)
	if err != nil {
		return nil, err
	}
	if o.DataDir == "" && len(lock.Plugins) > 0 {
		if o.DataDir, err = DataDir(); err != nil {
			return nil, err
		}
	}
	s := &Set{o: o}
	defer func() {
		if err != nil {
			s.Close()
		}
	}()
	p, err := embedded(ctx, std.Plugin(std.Env{Version: stdVersion, Root: o.Root, RunDir: o.RunDir}), o)
	if err != nil {
		return nil, err
	}
	s.plugins = append(s.plugins, p)
	var misfits error
	for _, pin := range lock.Plugins {
		p, err := start(ctx, pin, o)
		if err != nil {
			return nil, err
		}
		s.plugins = append(s.plugins, p)
		if !o.AnyVersion {
			misfits = lang.JoinIncompatible(misfits, p.fits())
		}
	}
	if err := s.register(); err != nil {
		// a manifest made for another sidera may not read: say that first
		return nil, cmp.Or(misfits, err)
	}
	if o.Check != nil {
		misfits = lang.JoinIncompatible(misfits, o.Check(s.Versions()))
	}
	if misfits != nil {
		return nil, misfits
	}
	if o.Warn != nil && !lang.Released() {
		o.Warn("this sidera has no version (it is not a release), so the ranges of sidera versions are not checked")
	}
	if o.Config != nil {
		var names []string
		for _, p := range s.plugins {
			names = append(names, p.manifest.GetName())
		}
		if err := o.Config.Check(names); err != nil {
			return nil, err
		}
	}
	for _, p := range s.plugins {
		if err := p.configure(ctx, o); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// Versions are those of the plugins, to compare the ranges of modules with.
func (s *Set) Versions() lang.Versions {
	v := lang.Versions{Plugins: map[string]string{}, PluginOf: s.PluginOf}
	for _, i := range s.Info() {
		if i.Version != "" {
			v.Plugins[i.Name] = i.Version
		}
	}
	return v
}

// Embed runs p alone, over memory; the conformance harness of the SDK
// (pkg/sdk/sdktest) uses it.
func Embed(ctx context.Context, p *sdk.Plugin, o Options) (*Set, error) {
	pl, err := embedded(ctx, p, o)
	if err != nil {
		return nil, err
	}
	s := &Set{o: o, plugins: []*Plugin{pl}}
	err = s.register()
	if err == nil {
		err = pl.configure(ctx, o)
	}
	if err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// register reads the manifests of the plugins into one registry, and fails
// when two offer the same namespace.
func (s *Set) register() error {
	providers := make([]lang.Provider, len(s.plugins))
	for i, p := range s.plugins {
		providers[i] = p
	}
	var err error
	s.Registry, err = lang.NewRegistry(providers...)
	return err
}

// stdVersion is the version of the embedded plugin, which is the binary's:
// the number means nothing on its own.
const stdVersion = "0.0.0"

// Finish runs what the plugins left for the end of the run.
func (s *Set) Finish() {
	ctx, cancel := context.WithTimeout(context.Background(), finishTimeout)
	defer cancel()
	var wg sync.WaitGroup
	for _, p := range s.plugins {
		wg.Go(func() { p.back.finish(ctx) })
	}
	wg.Wait()
}

// Close runs what is still left for the end of the run and stops the plugins.
func (s *Set) Close() {
	if !s.leave {
		s.Finish()
	}
	var wg sync.WaitGroup
	for _, p := range s.plugins {
		wg.Go(p.close)
	}
	wg.Wait()
}

// Leave makes Close skip what the plugins left for the end of the run: the
// run is not at its end, and is to be resumed.
func (s *Set) Leave() { s.leave = true }

// Info identifies a running plugin, for the run record.
type Info struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
	SHA256  string `json:"sha256,omitempty"`
	Sidera  string `json:"sidera,omitempty"` // the versions of sidera it works with
}

// Info lists the plugins; the embedded one has no version or hash of its own.
func (s *Set) Info() []Info {
	out := make([]Info, len(s.plugins))
	for i, p := range s.plugins {
		out[i] = Info{Name: p.manifest.GetName(), SHA256: p.hash}
		if p.hash != "" {
			out[i].Version, out[i].Sidera = p.manifest.GetVersion(), p.manifest.GetSidera()
		}
	}
	return out
}

// List adds the hosts that fleet plugin name finds to b.
func (s *Set) List(ctx context.Context, b *fleet.Builder, name string) error {
	i := slices.IndexFunc(s.plugins, func(p *Plugin) bool { return p.manifest.GetName() == name })
	if i < 0 {
		return fmt.Errorf("no plugin %q in %s", name, Lockfile)
	}
	p := s.plugins[i]
	if p.manifest.GetFleet() == nil {
		return fmt.Errorf("plugin %s is not a fleet source", name)
	}
	settings, refs, err := s.o.Config.Source(name, p.manifest.GetFleet())
	if err != nil {
		return err
	}
	allowed, err := s.o.Config.SourceSecrets(name, p.manifest.GetFleet())
	if err != nil {
		return err
	}
	secrets, err := s.o.reveal(ctx, refs)
	if err != nil {
		return err
	}
	r, err := pluginv1.NewFleetSourceClient(p.conn).List(ctx, &pluginv1.ListRequest{Config: settings, Secrets: secrets})
	if err != nil {
		settle(ctx, err)
		return rpc(err)
	}
	for _, g := range r.GetGroups() {
		vars, err := lang.PlainMap(g.GetVars())
		if err != nil {
			return fmt.Errorf("group %s: %w", g.GetName(), err)
		}
		if err := b.AddGroup(g.GetName(), vars, fleet.Access{}); err != nil {
			return err
		}
	}
	for _, h := range r.GetHosts() {
		vars, err := lang.PlainMap(h.GetVars())
		if err != nil {
			return fmt.Errorf("host %s: %w", h.GetName(), err)
		}
		s := fleet.Spec{
			Name: h.GetName(), Address: h.GetAddress(), Port: int(h.GetPort()), User: h.GetUser(),
			Become: h.GetBecome(), Groups: h.GetGroups(), Vars: vars,
		}
		if u := h.GetUnreachable(); u != "" {
			if s.Address != "" || len(u) > maxUnreachable {
				return fmt.Errorf("plugin %s: host %s: unreachable needs no address and at most %d bytes", name, h.GetName(), maxUnreachable)
			}
			s.Unreachable = "plugin " + name + ": " + u
		}
		if h.GetHostKeys() != "" {
			if s.HostKeys, err = fleet.ParseHostKeys(h.GetHostKeys()); err != nil {
				return fmt.Errorf("plugin %s: host %s: %w", name, h.GetName(), err)
			}
			s.HostKeysFrom = "plugin " + name
		}
		s.Jump = h.GetJump()
		for _, x := range []struct {
			field, text string
			to          *secret.Ref
		}{{"password", h.GetPassword(), &s.Password}, {"become_password", h.GetBecomePassword(), &s.BecomePassword}, {"ssh_key", h.GetSshKey(), &s.SSHKey}} {
			if x.text == "" {
				continue
			}
			// the text may be a password that the plugin should not have
			// sent: no error repeats it
			ref, err := secret.Parse(x.text)
			if err != nil {
				return fmt.Errorf("plugin %s: host %s: %s: want a reference to a secret, such as vault:kv/hosts/web-01#password, never its value", name, s.Name, x.field)
			}
			if !allowed.Allow(ref) {
				return fmt.Errorf("plugin %s: host %s: %s: not one of the secrets that sources.%s.secrets in %s allows (it lists %d)", name, s.Name, x.field, name, config.File, len(allowed))
			}
			*x.to = ref
		}
		if err := b.AddHost(s); err != nil {
			return err
		}
	}
	return nil
}

// Plugin is a running plugin.
type Plugin struct {
	manifest *pluginv1.Manifest
	pin      string // name and version, for errors
	callback uint32 // of the callbacks on the broker
	hash     string
	conn     grpc.ClientConnInterface
	client   pluginv1.ProviderClient
	back     *callbacks
	stderr   *lastBytes // nil for one over memory
	stop     func()
}

var _ lang.Provider = (*Plugin)(nil)

// newCallbacks makes what a plugin may call back. Without a transport, as in
// preflight, every use of a host fails.
func newCallbacks(name string, o Options) *callbacks {
	c := &callbacks{plugin: name, transport: o.Transport, events: o.Events, red: o.Redactor, grants: map[string]*grant{}}
	if c.transport == nil {
		c.transport = noTransport{}
	}
	return c
}

// embedded runs p over memory.
func embedded(ctx context.Context, p *sdk.Plugin, o Options) (*Plugin, error) {
	back := newCallbacks(p.Name, o)
	conn, stop, err := sdk.InProcess(p, back, back)
	if err != nil {
		return nil, err
	}
	pl := &Plugin{pin: p.Name, conn: conn, client: pluginv1.NewProviderClient(conn), back: back, stop: stop}
	if err := pl.describe(ctx); err != nil {
		stop()
		return nil, fmt.Errorf("plugin %s: %w", p.Name, err)
	}
	return pl, nil
}

// wired is the engine's end of a plugin's connection.
type wired struct {
	goplugin.NetRPCUnsupportedPlugin
	back *callbacks
}

type link struct {
	conn *grpc.ClientConn
	id   uint32 // of the callbacks on the broker
}

func (w *wired) GRPCServer(*goplugin.GRPCBroker, *grpc.Server) error {
	return errors.New("the engine is not a plugin")
}

// GRPCClient serves the callbacks on a connection of their own, which the
// plugin opens with the ID, and gives the connection to the plugin.
func (w *wired) GRPCClient(_ context.Context, b *goplugin.GRPCBroker, conn *grpc.ClientConn) (any, error) {
	id := b.NextId()
	go b.AcceptAndServe(id, func(opts []grpc.ServerOption) *grpc.Server {
		s := grpc.NewServer(append(opts, grpc.MaxRecvMsgSize(sdk.MaxMessage))...)
		pluginv1.RegisterExecutorServer(s, w.back)
		pluginv1.RegisterEventsServer(s, w.back)
		return s
	})
	return &link{conn: conn, id: id}, nil
}

// lastBytes keeps the end of what is written to it.
type lastBytes struct {
	mu sync.Mutex
	b  []byte
}

// Write keeps the last stderrTail bytes: the reason of a crash is at the end.
func (l *lastBytes) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.b = append(l.b, p...)
	if n := len(l.b) - stderrTail; n > 0 {
		l.b = bytes.Clone(l.b[n:])
	}
	return len(p), nil
}

// String is what was kept, for the message of a plugin that did not start,
// without what go-plugin logs in every plugin about its own start.
func (l *lastBytes) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	lines := slices.DeleteFunc(strings.Split(string(l.b), "\n"), func(s string) bool { return strings.HasPrefix(s, `{"@level":"debug"`) })
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// start runs a pinned plugin as far as its manifest. The binary must match its
// hash, and its manifest the name and version of the pin.
func start(ctx context.Context, pin Pin, o Options) (*Plugin, error) {
	fail := func(err error) (*Plugin, error) {
		return nil, fmt.Errorf("plugin %s %s: %w", pin.Name, pin.Version, err)
	}
	want, ok := pin.SHA256[Platform]
	if !ok {
		return fail(fmt.Errorf("not pinned for %s: install it, then run \"sidera plugin lock\"", Platform))
	}
	path := Binary(o.DataDir, pin.Name, pin.Version)
	have, err := Hash(path)
	if errors.Is(err, fs.ErrNotExist) {
		return fail(errors.New("not installed: run \"sidera plugin install\""))
	}
	if err != nil {
		return fail(err)
	}
	if have != want {
		return fail(fmt.Errorf("the binary does not match %s (SHA-256 %s, pinned %s): %s", Lockfile, have, want, path))
	}
	sum, err := hex.DecodeString(want)
	if err != nil {
		return fail(err)
	}

	back := newCallbacks(pin.Name, o)
	stderr := &lastBytes{}
	cmd := exec.Command(path) //nolint:gosec // the path is built from the checked pin, and the hash is checked
	cmd.Dir = o.Root          // where the paths of project_file arguments start
	client := goplugin.NewClient(&goplugin.ClientConfig{
		HandshakeConfig:  sdk.Handshake,
		Plugins:          goplugin.PluginSet{sdk.PluginKey: &wired{back: back}},
		Cmd:              cmd,
		AllowedProtocols: []goplugin.Protocol{goplugin.ProtocolGRPC},
		// again at the moment it starts
		SecureConfig: &goplugin.SecureConfig{Checksum: sum, Hash: sha256.New()},
		AutoMTLS:     true,
		SkipHostEnv:  true, // the operator's environment may hold secrets
		StartTimeout: startTimeout,
		Stderr:       stderr,
		Logger:       hclog.NewNullLogger(),
	})
	failed := func(err error) (*Plugin, error) {
		client.Kill()
		if s := stderr.String(); s != "" {
			err = fmt.Errorf("%w; it said: %s", err, s)
		}
		return fail(err)
	}
	proto, err := client.Client()
	if err != nil {
		return failed(err)
	}
	raw, err := proto.Dispense(sdk.PluginKey)
	if err != nil {
		return failed(err)
	}
	l := raw.(*link) // made by wired
	p := &Plugin{pin: pin.Name + " " + pin.Version, callback: l.id, hash: want, conn: l.conn, client: pluginv1.NewProviderClient(l.conn), back: back, stderr: stderr, stop: client.Kill}
	if err := p.describe(ctx); err != nil {
		return failed(err)
	}
	if n, v := p.manifest.GetName(), p.manifest.GetVersion(); n != pin.Name || v != pin.Version {
		return failed(fmt.Errorf("the binary says it is %s %s", n, v))
	}
	return p, nil
}

// reveal resolves the secrets of a plugin's settings.
func (o Options) reveal(ctx context.Context, refs map[string]secret.Ref) (map[string][]byte, error) {
	out := make(map[string][]byte, len(refs))
	for at, r := range refs {
		if o.Secret == nil {
			return nil, fmt.Errorf("%s: secret %s cannot be read here", at, r)
		}
		v, err := o.Secret(ctx, r)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", at, err)
		}
		out[at] = v
	}
	return out, nil
}

// describe reads the manifest.
func (p *Plugin) describe(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	var err error
	p.manifest, err = p.client.GetManifest(ctx, &pluginv1.GetManifestRequest{})
	settle(ctx, err)
	return rpc(err)
}

// fits checks that the plugin works with this version of sidera.
func (p *Plugin) fits() error {
	return lang.CheckPlugin(p.manifest.GetName(), p.manifest.GetVersion(), p.manifest.GetSidera())
}

// configure sends the plugin its settings, which may hold secrets: only once
// its name and its versions are checked.
func (p *Plugin) configure(ctx context.Context, o Options) error {
	if o.Manifests && !slices.Contains(o.Configure, p.manifest.GetName()) {
		return nil
	}
	err := p.sendSettings(ctx, o)
	if err == nil {
		return nil
	}
	if p.stderr != nil {
		if s := p.stderr.String(); s != "" {
			err = fmt.Errorf("%w; it said: %s", err, s)
		}
	}
	return fmt.Errorf("plugin %s: %w", p.pin, err)
}

// sendSettings gives a plugin its part of sidera.yaml and the secrets in it,
// once, as it starts. Only then can its operations run.
func (p *Plugin) sendSettings(ctx context.Context, o Options) error {
	ctx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	settings, refs, err := o.Config.Plugin(p.manifest.GetName(), p.manifest.GetConfig())
	if err != nil {
		return err
	}
	secrets, err := o.reveal(ctx, refs)
	if err != nil {
		return err
	}
	_, err = p.client.Configure(ctx, &pluginv1.ConfigureRequest{RunId: o.RunID, CallbackId: p.callback, Config: settings, Secrets: secrets})
	settle(ctx, err)
	return rpc(err)
}

// close asks the plugin to end, and then stops its process, answer or not.
func (p *Plugin) close() {
	ctx, cancel := context.WithTimeout(context.Background(), stopTimeout)
	defer cancel()
	// best effort: the process is stopped next, whatever it answers
	_, _ = p.client.Shutdown(ctx, &pluginv1.ShutdownRequest{})
	p.stop()
}

// rpc strips the gRPC wording from an error.
func rpc(err error) error {
	if err == nil {
		return nil
	}
	s, _ := status.FromError(err)
	return fmt.Errorf("%s (%s)", s.Message(), s.Code())
}

// settle waits for the deadline of ctx if err says that it has passed. The
// plugin has a timer of its own, which may fire a moment earlier; whoever asks
// ctx next must hear of a timeout, not of a failure.
func settle(ctx context.Context, err error) {
	d, ok := ctx.Deadline()
	if ok && status.Code(err) == codes.DeadlineExceeded && time.Until(d) < time.Second {
		<-ctx.Done()
	}
}

// Describe lists the settings of every plugin.
func (s *Set) Describe() ([]config.Setting, error) {
	var out []config.Setting
	for _, p := range s.plugins {
		m := p.manifest
		ss, err := s.o.Config.Describe(m.GetName(), m.GetConfig(), m.GetFleet())
		if err != nil {
			return nil, err
		}
		out = append(out, ss...)
	}
	return out, nil
}

// Manifest is what the plugin exports.
func (p *Plugin) Manifest() *pluginv1.Manifest { return p.manifest }

// Deferred implements lang.Deferrer.
func (p *Plugin) Deferred(taskID string) ([][]byte, error) { return p.back.deferred(taskID) }

// Defer implements lang.Deferrer.
func (p *Plugin) Defer(sc lang.Scope, scriptlets [][]byte) error { return p.back.again(sc, scriptlets) }

// Call runs Check or Apply under a handle that dies with it.
func (p *Plugin) Call(ctx context.Context, s lang.Scope, apply bool, req *pluginv1.CallRequest) (*pluginv1.CallResponse, error) {
	handle, revoke := p.back.grant(ctx, s)
	defer revoke()
	req.Handle = handle
	f := p.client.Check
	if apply {
		f = p.client.Apply
	}
	resp, err := f(ctx, req)
	if err != nil {
		settle(ctx, err)
		return nil, rpc(err)
	}
	return resp, nil
}

// Connect opens an endpoint.
func (p *Plugin) Connect(ctx context.Context, req *pluginv1.ConnectRequest) error {
	r, err := p.client.Connect(ctx, req)
	if err != nil {
		settle(ctx, err)
		return rpc(err)
	}
	if e := r.GetError(); e != nil {
		return errors.New(e.GetMessage())
	}
	return nil
}

// Disconnect closes an endpoint.
func (p *Plugin) Disconnect(ctx context.Context, id string) error {
	_, err := p.client.Disconnect(ctx, &pluginv1.DisconnectRequest{EndpointId: id})
	return rpc(err)
}

// releaseTimeout bounds the release of a run's leases.
const releaseTimeout = 30 * time.Second

// sourceOf is the plugin that serves a backend of secrets, or nil.
func (s *Set) sourceOf(backend string) *Plugin { return s.named(s.SecretBackends()[backend]) }

// named is the plugin with a name, or nil.
func (s *Set) named(name string) *Plugin {
	for _, p := range s.plugins {
		if p.manifest.GetName() == name {
			return p
		}
	}
	return nil
}

// ResolveSecret asks the plugin that serves r's backend for its value
// (.specs/sidera-secret-sources.md §3). It is the Source of a secret.Run.
func (s *Set) ResolveSecret(ctx context.Context, r secret.Ref) ([]byte, string, error) {
	p := s.sourceOf(r.Backend)
	if p == nil {
		return nil, "", fmt.Errorf("no plugin in %s resolves %q; install one that does, such as sidera-%s-plugin", Lockfile, r.Backend, r.Backend)
	}
	res, err := pluginv1.NewSecretSourceClient(p.conn).Resolve(ctx, &pluginv1.ResolveRequest{Backend: r.Backend, Location: r.Location, RunId: s.o.RunID})
	if err != nil {
		return nil, "", p.refusal(ctx, err)
	}
	return res.GetValue(), res.GetLease(), nil
}

// refusal is the error of a call to a source of p, with the name of the plugin
// and the kind that the source gave.
func (p *Plugin) refusal(ctx context.Context, err error) error {
	settle(ctx, err)
	if ctx.Err() != nil {
		return fmt.Errorf("plugin %s: %w", p.manifest.GetName(), ctx.Err())
	}
	var e *sdk.Error
	if errors.As(sdk.FromStatus(err), &e) && e.Kind != "" {
		return fmt.Errorf("plugin %s: %s: %s", p.manifest.GetName(), e.Kind, e.Message)
	}
	return fmt.Errorf("plugin %s: %w", p.manifest.GetName(), rpc(err))
}

// CheckSigner says whether a plugin signs SSH certificates for backend, before
// any is needed.
func (s *Set) CheckSigner(backend string) error {
	if s.CertificateBackends()[backend] != "" {
		return nil
	}
	if p := s.SecretBackends()[backend]; p != "" {
		return fmt.Errorf("plugin %s resolves secrets of %q, but this version of it signs no SSH certificates", p, backend)
	}
	return fmt.Errorf("no plugin in %s signs SSH certificates for %q; install one that does, such as sidera-vault-plugin", Lockfile, backend)
}

// Sign asks the plugin that serves the backend of r for an SSH certificate
// (.specs/sidera-identity.md §2). It is the Sign of a remote.Pool, which checks
// what comes back.
func (s *Set) Sign(ctx context.Context, r *pluginv1.SignRequest) (string, error) {
	if err := s.CheckSigner(r.GetBackend()); err != nil {
		return "", err
	}
	p := s.named(s.CertificateBackends()[r.GetBackend()])
	r.RunId = s.o.RunID
	res, err := pluginv1.NewCertificateSourceClient(p.conn).Sign(ctx, r)
	if err != nil {
		return "", p.refusal(ctx, err)
	}
	return res.GetCertificate(), nil
}

// ReleaseSecrets lets the plugins go of a run's leases, by backend, with a
// context of its own: it runs when the run has ended, however it ended. A
// failure is a warning naming the backend and the count, never a lease.
func (s *Set) ReleaseSecrets(leases map[string][]string) {
	ctx, cancel := context.WithTimeout(context.Background(), releaseTimeout)
	defer cancel()
	for _, b := range slices.Sorted(maps.Keys(leases)) {
		l := leases[b]
		var err error
		if p := s.sourceOf(b); p == nil {
			err = errors.New("no plugin serves it")
		} else if _, rerr := pluginv1.NewSecretSourceClient(p.conn).Release(ctx, &pluginv1.ReleaseRequest{Leases: l}); rerr != nil {
			err = sdk.FromStatus(rerr)
		}
		if err != nil && s.o.Events != nil {
			_ = s.o.Events.Emit("", event.Warn, map[string]any{"msg": fmt.Sprintf("secret backend %s: %d leases not released: %v", b, len(l), err), "backend": b})
		}
	}
}

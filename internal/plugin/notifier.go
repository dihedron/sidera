package plugin

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	yaml "go.yaml.in/yaml/v3"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/dihedron/sidera/internal/lang"
	"github.com/dihedron/sidera/internal/secret"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
	"github.com/dihedron/sidera/pkg/sdk"
)

const (
	// noticeTimeout is how long a notice may take.
	noticeTimeout = 10 * time.Second
	// maxReason is how much of what a plugin says of a failure is kept.
	maxReason = 1 << 10
)

// Notifier sends notices of "sidera serve" through the channels of one plugin
// (.specs/sidera-serve-notices.md §4). It outlives the plugin: one that ends,
// or that had to be stopped because it did not answer, starts again with the
// next notice. It is safe for concurrent use.
type Notifier struct {
	start    func(context.Context) (*Plugin, error)
	channels map[string]*pluginv1.Schema
	timeout  time.Duration

	mu     sync.Mutex
	p      *Plugin // nil: it has to start
	closed bool
}

// OpenNotifier starts a pinned plugin for its channels. It is no part of a
// project and of no run: it gets no settings of its own, and reaches no host.
func OpenNotifier(ctx context.Context, dataDir string, pin Pin) (*Notifier, error) {
	o := Options{DataDir: dataDir}
	return newNotifier(ctx, func(ctx context.Context) (*Plugin, error) {
		p, err := start(ctx, pin, o)
		if err != nil {
			return nil, err
		}
		if err = p.fits(); err == nil {
			err = p.configure(ctx, o)
		}
		if err != nil {
			p.close()
			return nil, err
		}
		return p, nil
	})
}

// EmbedNotifier runs p in memory, for the channels that sidera has built in and
// for the conformance harness of the SDK.
func EmbedNotifier(ctx context.Context, p *sdk.Plugin) (*Notifier, error) {
	return newNotifier(ctx, func(ctx context.Context) (*Plugin, error) {
		pl, err := embedded(ctx, p, Options{})
		if err != nil {
			return nil, err
		}
		if err := pl.configure(ctx, Options{}); err != nil {
			pl.close()
			return nil, err
		}
		return pl, nil
	})
}

// newNotifier starts the plugin, to learn what channels it has.
func newNotifier(ctx context.Context, start func(context.Context) (*Plugin, error)) (*Notifier, error) {
	n := &Notifier{start: start, channels: map[string]*pluginv1.Schema{}, timeout: noticeTimeout}
	var err error
	if n.p, err = start(ctx); err != nil {
		return nil, err
	}
	for _, c := range n.p.manifest.GetChannels() {
		s := c.GetSettings()
		if s == nil {
			s = &pluginv1.Schema{}
		}
		n.channels[c.GetKind()] = s
	}
	return n, nil
}

// Settings are those of one channel, as Send takes them.
type Settings struct {
	Values  *pluginv1.Map
	Secrets map[string][]byte // by the path of the setting
}

// Settings reads the settings of a channel of a kind from a node of a YAML
// file, nil for none, and has reveal give the value of each secret. at is what
// errors call the node.
func (n *Notifier) Settings(ctx context.Context, kind string, node *yaml.Node, file, at string, reveal func(context.Context, secret.Ref) ([]byte, error)) (*Settings, error) {
	schema, ok := n.channels[kind]
	if !ok {
		return nil, fmt.Errorf("the plugin has no channel of the kind %q: it has %s", kind, strings.Join(slices.Sorted(maps.Keys(n.channels)), ", "))
	}
	m, refs, err := lang.Settings(schema, node, file, at)
	if err != nil {
		return nil, err
	}
	secrets, err := Options{Secret: reveal}.reveal(ctx, refs)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", at, err)
	}
	return &Settings{Values: m, Secrets: secrets}, nil
}

// running is the plugin, started if it is not.
func (n *Notifier) running(ctx context.Context) (*Plugin, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.closed {
		return nil, errors.New("the server stops")
	}
	if n.p == nil {
		p, err := n.start(ctx)
		if err != nil {
			return nil, err
		}
		n.p = p
	}
	return n.p, nil
}

// drop stops the process p, unless another notice did so already and its
// successor runs. One in memory stays: it is our own code, which keeps the
// deadline.
func (n *Notifier) drop(p *Plugin) {
	if p.stderr == nil {
		return
	}
	n.mu.Lock()
	mine := n.p == p
	if mine {
		n.p = nil
	}
	n.mu.Unlock()
	if mine {
		p.stop() // it is not asked: it did not answer
	}
}

// Send sends a notice once, within ten seconds. A failure is an sdk.Error,
// whose kind is "timeout" if the plugin did not answer, and "" if it failed
// itself. Its message is the plugin's own, and not for the pages.
func (n *Notifier) Send(ctx context.Context, kind string, settings *Settings, notice sdk.Notice) error {
	p, err := n.running(ctx)
	if err != nil {
		return &sdk.Error{Message: err.Error()}
	}
	call, cancel := context.WithTimeout(ctx, n.timeout)
	defer cancel()
	r, err := pluginv1.NewNotifierClient(p.conn).Send(call, &pluginv1.SendRequest{Kind: kind, Settings: settings.Values, Secrets: settings.Secrets, Notice: notice.Message()})
	if err == nil {
		if e := r.GetError(); e != nil {
			return &sdk.Error{Kind: e.GetKind(), Message: sdk.Tail(e.GetMessage(), maxReason)}
		}
		return nil
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return ctx.Err() // the server stops
	}
	e := &sdk.Error{Message: rpc(err).Error()}
	if status.Code(err) == codes.DeadlineExceeded {
		e.Kind = "timeout"
	}
	n.drop(p)
	if p.stderr != nil {
		if s := p.stderr.String(); s != "" {
			e.Message += "; it said: " + s
		}
	}
	e.Message = sdk.Tail(e.Message, maxReason)
	return e
}

// Close stops the plugin for good.
func (n *Notifier) Close() {
	n.mu.Lock()
	p := n.p
	n.p, n.closed = nil, true
	n.mu.Unlock()
	if p != nil {
		p.close()
	}
}

// FromPackage copies the plugin of a pin to dataDir from dir, where the
// packages of the operating system put it. It does nothing if the plugin is
// there already, or in neither place: starting it says so. Whether what is in
// dataDir is what the pin says is for the start to check, too.
func FromPackage(dataDir, dir string, pin Pin) error {
	path := Binary(dataDir, pin.Name, pin.Version)
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	file := Binary(dir, pin.Name, pin.Version)
	have, err := Hash(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("plugin %s: %w", pin.Name, err)
	}
	if want := pin.SHA256[Platform]; have != want {
		return fmt.Errorf("plugin %s %s: the package has another binary than the configuration allows (SHA-256 %s, allowed %s): %s", pin.Name, pin.Version, have, want, file)
	}
	src, err := os.Open(file) //nolint:gosec // the path is built from the checked pin
	if err != nil {
		return fmt.Errorf("plugin %s: %w", pin.Name, err)
	}
	defer func() { _ = src.Close() }()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("plugin %s: %w", pin.Name, err)
	}
	if err := writeFile(path, src, 0o700); err != nil {
		return fmt.Errorf("plugin %s: %w", pin.Name, err)
	}
	return nil
}

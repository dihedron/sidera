package notice

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"

	yaml "go.yaml.in/yaml/v3"

	"github.com/dihedron/sidera/internal/lang"
	"github.com/dihedron/sidera/internal/plugin"
	"github.com/dihedron/sidera/internal/redact"
	"github.com/dihedron/sidera/internal/secret"
	"github.com/dihedron/sidera/internal/serve/store"
	"github.com/dihedron/sidera/pkg/sdk"
)

// Log is the kind that writes to the log of the server, to try notices out.
const Log = "log"

// Builtin tells whether a kind of channel is one of sidera's own.
func Builtin(kind string) bool {
	return kind == store.SMTP || kind == "slack" || kind == "webhook" || kind == Log
}

// builtin has sidera's own kinds, as a plugin has its: they pass the same
// checks, and nothing else in the server knows how any of them sends.
func builtin(log *slog.Logger) *sdk.Plugin {
	return &sdk.Plugin{
		Name: "notices", Version: "0.0.0", Sidera: "[0.0.0,)", Doc: "The channels built into sidera",
		Channels: []sdk.Channel{
			sdk.ChannelOf[smtpSettings]{Kind: store.SMTP, Doc: "E-mail", Send: func(ctx context.Context, s smtpSettings, n sdk.Notice) error { return s.send(ctx, n) }},
			sdk.ChannelOf[slackSettings]{Kind: "slack", Doc: "Slack, and what takes the same messages: Mattermost, Rocket.Chat", Send: func(ctx context.Context, s slackSettings, n sdk.Notice) error { return s.send(ctx, n) }},
			sdk.ChannelOf[webhookSettings]{Kind: "webhook", Doc: "JSON to an address, signed as Standard Webhooks has it", Send: func(ctx context.Context, s webhookSettings, n sdk.Notice) error { return s.send(ctx, n) }},
			sdk.ChannelOf[struct{}]{Kind: Log, Doc: "The log of the server", Send: func(_ context.Context, _ struct{}, n sdk.Notice) error {
				log.Info("a notice", "id", n.ID, "event", n.Event, "subject", n.Subject, "text", n.Text)
				return nil
			}},
		},
	}
}

// Config is a channel in the configuration of a worker.
type Config struct {
	Name, Kind string
	Plugin     *plugin.Pin // that has the kind; nil: sidera
	Settings   *yaml.Node  // nil: none
	At         string      // what errors call it, such as channels[0]
}

// Options are those of Open.
type Options struct {
	Channels []Config
	File     string // the configuration, for errors
	BaseURL  string // that people reach the pages at
	// DataDir is where plugins start from, and Packages where the packages of
	// the operating system put them.
	DataDir, Packages string
	Log               *slog.Logger
}

// Channels sends notices. It is safe for concurrent use.
type Channels struct {
	o         Options
	known     []store.Channel
	by        map[string]*channel
	notifiers map[string]*plugin.Notifier // by name and version of the plugin; "" for sidera's own
	red       *redact.Redactor
}

type channel struct {
	kind     string
	notifier *plugin.Notifier
	settings *plugin.Settings
}

// Open starts the plugins of the channels and reads the settings of all. It
// fails for any that could not send: better now than at the first failure at
// night.
func Open(ctx context.Context, o Options) (_ *Channels, err error) {
	c := &Channels{o: o, by: map[string]*channel{}, notifiers: map[string]*plugin.Notifier{}, red: redact.New()}
	defer func() {
		if err != nil {
			c.Close()
		}
	}()
	for _, conf := range o.Channels {
		if err := c.add(ctx, conf); err != nil {
			return nil, fmt.Errorf("%s (%s): %w", conf.At, conf.Name, err)
		}
	}
	return c, nil
}

// add opens one channel.
func (c *Channels) add(ctx context.Context, conf Config) error {
	n, err := c.notifier(ctx, conf.Plugin)
	if err != nil {
		return err
	}
	if conf.Settings != nil {
		if err := lang.CheckSettings(conf.Settings, c.o.File); err != nil {
			return err
		}
	}
	resolver := secret.Resolver{Root: filepath.Dir(c.o.File)}
	s, err := n.Settings(ctx, conf.Kind, conf.Settings, c.o.File, conf.At+".settings", func(ctx context.Context, r secret.Ref) ([]byte, error) {
		if !secret.Builtin(r.Backend) {
			return nil, fmt.Errorf("secret %s: want env:NAME or file:PATH", r)
		}
		v, err := resolver.Resolve(ctx, r)
		c.red.Add(string(v))
		return v, err
	})
	if err != nil {
		return err
	}
	k := store.Channel{Name: conf.Name, Kind: conf.Kind}
	if conf.Plugin == nil {
		if err := check(conf.Kind, s); err != nil {
			return err
		}
		if conf.Kind == store.SMTP {
			k.Domains = texts(s, "domains")
		}
	}
	c.known = append(c.known, k)
	c.by[conf.Name] = &channel{kind: conf.Kind, notifier: n, settings: s}
	return nil
}

// notifier is the plugin that has a channel, started once for all of its
// channels.
func (c *Channels) notifier(ctx context.Context, pin *plugin.Pin) (n *plugin.Notifier, err error) {
	name := ""
	if pin != nil {
		name = pin.Name + " " + pin.Version
	}
	if n := c.notifiers[name]; n != nil {
		return n, nil
	}
	if pin == nil {
		n, err = plugin.EmbedNotifier(ctx, builtin(c.o.Log))
	} else if err = plugin.FromPackage(c.o.DataDir, c.o.Packages, *pin); err == nil {
		n, err = plugin.OpenNotifier(ctx, c.o.DataDir, *pin)
	}
	if err != nil {
		return nil, err
	}
	c.notifiers[name] = n
	return n, nil
}

// text and texts give a setting of a channel; "" or none if it is not set.
func text(s *plugin.Settings, name string) string {
	return s.Values.GetFields()[name].GetString_()
}

func texts(s *plugin.Settings, name string) []string {
	var out []string
	for _, v := range s.Values.GetFields()[name].GetList().GetItems() {
		out = append(out, v.GetString_())
	}
	return out
}

// check refuses the settings of a kind of sidera's own that could never send
// anything, which their schema does not see.
func check(kind string, s *plugin.Settings) error {
	switch kind {
	case store.SMTP:
		return smtpSettings{Server: text(s, "server"), User: text(s, "user"), Password: s.Secrets["password"], From: text(s, "from"), Domains: texts(s, "domains"), CA: text(s, "ca")}.check()
	case "slack":
		return slackSettings{URL: s.Secrets["url"], CA: text(s, "ca")}.check()
	case "webhook":
		return webhookSettings{URL: text(s, "url"), Secret: s.Secrets["secret"], CA: text(s, "ca")}.check()
	}
	return nil
}

// Known are the channels, as the pages may know them.
func (c *Channels) Known() []store.Channel { return c.known }

// reasons are what the pages say of a message that was not sent. What a server
// or a plugin says itself is in the log only.
var reasons = map[string]string{
	"unavailable":      "it could not be reached, or was too busy",
	"permission":       "it refused the message: look at the user, the password or the address in the configuration",
	"not_found":        "it does not know the address any more",
	"invalid_argument": "it did not take the message or its address",
	"certificate":      "it offered no encryption, or its certificate is not trusted",
	"timeout":          "it did not answer in time",
}

// Send sends a notice once. why is for the pages if that fails, and err for the
// log, without the secrets of the channels; both are empty if it was sent.
func (c *Channels) Send(ctx context.Context, n *store.Notice) (why string, err error) {
	ch := c.by[n.Channel]
	if ch == nil {
		return "no worker has the channel", errors.New("no such channel")
	}
	if err = ch.notifier.Send(ctx, ch.kind, ch.settings, Compose(n, c.o.BaseURL)); err == nil {
		return "", nil
	}
	var e *sdk.Error
	if errors.As(err, &e) {
		why = reasons[e.Kind]
	}
	if why == "" {
		why = "the plugin failed: the log of the worker says why"
	}
	return why, errors.New(c.red.String(err.Error()))
}

// Close stops the plugins.
func (c *Channels) Close() {
	for _, n := range c.notifiers {
		n.Close()
	}
}

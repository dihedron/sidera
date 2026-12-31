package serve

import (
	"cmp"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	yaml "go.yaml.in/yaml/v3"

	"github.com/dihedron/sidera/internal/durability/dbos"
	"github.com/dihedron/sidera/internal/identity"
	"github.com/dihedron/sidera/internal/plugin"
	"github.com/dihedron/sidera/internal/secret"
	"github.com/dihedron/sidera/internal/serve/attest"
	"github.com/dihedron/sidera/internal/serve/notice"
	"github.com/dihedron/sidera/internal/serve/signin"
	"github.com/dihedron/sidera/internal/serve/store"
	"github.com/dihedron/sidera/internal/serve/syslog"
)

// file is the configuration of a server (.specs/sidera-serve.md §6).
type file struct {
	Listen    string `yaml:"listen"`
	PublicURL string `yaml:"public_url"`
	TLS       struct {
		Certificate string `yaml:"certificate"`
		Key         string `yaml:"key"`
	} `yaml:"tls"`
	Proxy bool `yaml:"proxy"`
	State struct {
		URL      string `yaml:"url"`
		Password string `yaml:"password"`
		Key      string `yaml:"key"`
		WebUser  string `yaml:"web_user"`
	} `yaml:"state"`
	Directory string    `yaml:"directory"`
	Runs      int       `yaml:"runs"`
	Events    string    `yaml:"events"`
	Syslog    string    `yaml:"syslog"`
	Plugins   []allowed `yaml:"plugins"`
	Channels  []struct {
		Name     string    `yaml:"name"`
		Kind     string    `yaml:"kind"`
		Plugin   string    `yaml:"plugin"`
		Settings yaml.Node `yaml:"settings"`
	} `yaml:"channels"`
	Identity struct {
		SPIFFE string `yaml:"spiffe"`
		Attest string `yaml:"attest"`
	} `yaml:"identity"`
	SignIn signIn `yaml:"sign_in"`
}

// allowed is a plugin that may start.
type allowed struct {
	Name    string `yaml:"name"`
	Version string `yaml:"version"`
	SHA256  string `yaml:"sha256"`
}

// settings are what a server does, wherever that is said.
type settings struct {
	development, web, worker    bool
	listen, publicURL           string
	certificate, certificateKey string // files; "" for no TLS
	proxy                       bool
	url, password, webUser      string
	key                         []byte
	directory                   string
	runs                        int
	events                      time.Duration
	syslog                      string // "" for none
	plugins                     []allowed
	channels                    []notice.Config
	file                        string // the configuration
	providers                   []signin.Provider
	agent, attest               string // the sockets of the SPIFFE agent, and of the worker for it; "" for no identities
	noLocal                     bool   // no local user may sign in
	emergency                   string // the only one who may; "" for all
}

// maxFile is the size that a configuration may have.
const maxFile = 1 << 20

var hash = regexp.MustCompile(`^[0-9a-f]{64}$`)

// load reads the configuration in name for a role, or for both if role is "".
// It takes only what the role needs: a web process does not even read the key
// that seals the runs.
func load(ctx context.Context, name, role string) (*settings, error) {
	f, err := os.Open(name) //nolint:gosec // the administrator's file
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	c := file{Listen: "127.0.0.1:7433", Directory: "/var/lib/sidera", Runs: 4, Events: "2160h", Syslog: syslog.Default}
	b, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxFile {
		return nil, fmt.Errorf("%s: larger than %d bytes", name, maxFile)
	}
	if err := parse(b, &c); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	set, err := c.settings(ctx, filepath.Dir(name), role)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	set.file = name
	return set, nil
}

// parse reads one YAML document into c, and refuses names it does not know.
func parse(b []byte, c *file) error {
	d := yaml.NewDecoder(strings.NewReader(string(b)))
	d.KnownFields(true)
	if err := d.Decode(c); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if err := d.Decode(&yaml.Node{}); !errors.Is(err, io.EOF) {
		return errors.New("want one YAML document")
	}
	return nil
}

// settings checks the configuration and reads its secrets. Paths of files are
// from dir, that of the configuration.
func (c *file) settings(ctx context.Context, dir, role string) (*settings, error) {
	set := &settings{
		web: role != "worker", worker: role != "web", url: c.State.URL, webUser: c.State.WebUser, syslog: c.Syslog, plugins: c.Plugins,
	}
	if set.syslog == "none" {
		set.syslog = ""
	}
	if set.url == "" {
		return nil, errors.New("state.url is not set: the PostgreSQL database of the server")
	}
	read := func(name, ref string) (string, error) {
		r, err := secret.Parse(ref)
		if err != nil {
			return "", fmt.Errorf("%s: want a reference, such as file:/etc/sidera/password", name) // not the text: it may be the secret
		}
		v, err := secret.Resolver{Root: dir}.Resolve(ctx, r)
		if err != nil {
			return "", fmt.Errorf("%s: %w", name, err)
		}
		return strings.TrimRight(string(v), "\r\n"), nil
	}
	var err error
	if err := c.identity(set); err != nil {
		return nil, err
	}
	if c.State.Password != "" {
		if set.password, err = read("state.password", c.State.Password); err != nil {
			return nil, err
		}
	}
	if set.web {
		if err := c.pages(set, dir); err != nil {
			return nil, err
		}
		if err := c.SignIn.settings(set, dir, read); err != nil {
			return nil, err
		}
	}
	if !set.worker {
		return set, nil
	}
	if c.State.Key == "" {
		return nil, errors.New("state.key is not set: it seals what the database holds of the runs, and all workers have the same. Make one with: openssl rand -base64 32")
	}
	k, err := read("state.key", c.State.Key)
	if err != nil {
		return nil, err
	}
	if set.key, err = base64.StdEncoding.DecodeString(k); err != nil || len(set.key) != dbos.KeySize {
		return nil, fmt.Errorf("state.key: want %d bytes in base64, as openssl rand -base64 %d makes them", dbos.KeySize, dbos.KeySize)
	}
	set.runs, set.directory = c.Runs, c.Directory
	if set.runs < 1 {
		return nil, errors.New("runs: want at least 1")
	}
	if !filepath.IsAbs(set.directory) {
		return nil, fmt.Errorf("directory %q: want an absolute path", set.directory)
	}
	if set.events, err = time.ParseDuration(c.Events); err != nil || set.events < 0 {
		return nil, fmt.Errorf("events %q: want a time such as 2160h, or 0s for ever", c.Events)
	}
	for i, p := range c.Plugins {
		if err := plugin.CheckName(p.Name, p.Version); err != nil {
			return nil, fmt.Errorf("plugins[%d]: %w", i, err)
		}
		if !hash.MatchString(p.SHA256) {
			return nil, fmt.Errorf("plugins[%d]: sha256: want 64 lower-case hexadecimal digits", i)
		}
	}
	if err := c.notices(set); err != nil {
		return nil, err
	}
	return set, nil
}

// identity takes the agent that gives runs an identity into set, if there is
// one (.specs/sidera-identity.md §3). The pages have to know too: they show the
// entry that a voyage needs.
func (c *file) identity(set *settings) error {
	i := c.Identity
	if i.SPIFFE == "" {
		if i.Attest != "" {
			return errors.New("identity.attest needs identity.spiffe")
		}
		return nil
	}
	if err := (identity.SPIFFE{Socket: i.SPIFFE}).Check(); err != nil {
		return err
	}
	set.agent, set.attest = i.SPIFFE, cmp.Or(i.Attest, "/run/sidera/attest.sock")
	if !filepath.IsAbs(set.attest) {
		return fmt.Errorf("identity.attest %q: want an absolute path", set.attest)
	}
	if set.worker && !attest.Supported {
		return errors.New("identity: runs get an identity on Linux only")
	}
	return nil
}

// notices takes the channels for notices into set. Their settings are read when
// the plugins that have them run (.specs/sidera-serve-notices.md §3).
func (c *file) notices(set *settings) error {
	for i, ch := range c.Channels {
		at := fmt.Sprintf("channels[%d]", i)
		if err := store.CheckName(ch.Name); err != nil {
			return fmt.Errorf("%s: %w", at, err)
		}
		if slices.ContainsFunc(set.channels, func(o notice.Config) bool { return o.Name == ch.Name }) {
			return fmt.Errorf("%s: there is a channel %s already", at, ch.Name)
		}
		conf := notice.Config{Name: ch.Name, Kind: ch.Kind, At: at}
		if !ch.Settings.IsZero() {
			conf.Settings = &ch.Settings
		}
		switch {
		case ch.Kind == "":
			return fmt.Errorf("%s: want a kind, such as smtp", at)
		case ch.Plugin == "" && !notice.Builtin(ch.Kind):
			return fmt.Errorf("%s: kind %q: sidera has smtp, slack, webhook and log; one of a plugin wants plugin: NAME VERSION", at, ch.Kind)
		case ch.Plugin != "" && notice.Builtin(ch.Kind):
			return fmt.Errorf("%s: kind %q is sidera's own, and no plugin's", at, ch.Kind)
		case ch.Plugin != "":
			i := slices.IndexFunc(c.Plugins, func(p allowed) bool { return p.Name+" "+p.Version == ch.Plugin })
			if i < 0 {
				return fmt.Errorf("%s: plugin %q: want the NAME VERSION of one of plugins, which says what may start", at, ch.Plugin)
			}
			p := c.Plugins[i]
			conf.Plugin = &plugin.Pin{Name: p.Name, Version: p.Version, SHA256: map[string]string{plugin.Platform: p.SHA256}}
		}
		set.channels = append(set.channels, conf)
	}
	if len(set.channels) == 0 || set.publicURL != "" {
		return nil
	}
	var err error
	if set.publicURL, err = c.public(); err != nil {
		return fmt.Errorf("the notices have links to the pages: %w", err)
	}
	return nil
}

// public is public_url, without a slash at its end.
func (c *file) public() (string, error) {
	u, err := url.Parse(c.PublicURL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return "", fmt.Errorf("public_url %q: want the address that people type, such as https://sidera.example.org", c.PublicURL)
	}
	return "https://" + u.Host, nil
}

// pages takes what the web role needs into set.
func (c *file) pages(set *settings, dir string) error {
	var err error
	if set.publicURL, err = c.public(); err != nil {
		return err
	}
	set.listen, set.proxy = c.Listen, c.Proxy
	if (c.TLS.Certificate == "") != (c.TLS.Key == "") {
		return errors.New("tls: want both certificate and key")
	}
	if c.TLS.Certificate != "" {
		set.certificate, set.certificateKey = from(dir, c.TLS.Certificate), from(dir, c.TLS.Key)
		return nil
	}
	if !c.Proxy && !loopback(c.Listen) {
		return fmt.Errorf("listen %s: without tls the server listens on this machine only, unless proxy says that a reverse proxy ends TLS in front of it", c.Listen)
	}
	return nil
}

// from is a path as seen from dir.
func from(dir, name string) string {
	if filepath.IsAbs(name) {
		return name
	}
	return filepath.Join(dir, name)
}

// open connects to the database. Only a process with a worker makes the
// tables: the database user of a web process may not.
func (set *settings) open(ctx context.Context, audited func(string, store.Entry)) (*store.Store, error) {
	return store.Open(ctx, set.url, set.password, store.Options{NoMigrate: !set.worker, WebUser: set.webUser, GitOnly: !set.development, Emergency: set.emergency, Audited: audited})
}

// allow checks the plugins that projects pin, or is nil in development mode,
// where all may start.
func (set *settings) allow() func(plugin.Pin) error {
	if set.development {
		return nil
	}
	return func(p plugin.Pin) error {
		for _, a := range set.plugins {
			if a.Name == p.Name && a.Version == p.Version && a.SHA256 == p.SHA256[plugin.Platform] {
				return nil
			}
		}
		return fmt.Errorf("the plugin %s %s, with the hash that the project pins for %s, is not among the plugins that the configuration of the server allows", p.Name, p.Version, plugin.Platform)
	}
}

// certificate is that of the web server, read again when its file changes, so
// that a renewal needs no restart.
type certificate struct {
	cert, key string
	log       *slog.Logger

	mu      sync.Mutex
	pair    *tls.Certificate
	made    time.Time // of the file that pair is from
	checked time.Time
}

// recheck is how often the file is looked at.
const recheck = 10 * time.Second

// read reads the files, if they have changed.
func (c *certificate) read() error {
	info, err := os.Stat(c.cert)
	if err != nil {
		return fmt.Errorf("tls: %w", err)
	}
	if c.pair != nil && info.ModTime().Equal(c.made) {
		return nil
	}
	pair, err := tls.LoadX509KeyPair(c.cert, c.key)
	if err != nil {
		return fmt.Errorf("tls: %w", err)
	}
	c.pair, c.made = &pair, info.ModTime()
	return nil
}

// get gives the certificate for a connection. While a new one cannot be read,
// such as when only one of its two files is there yet, the old one serves.
func (c *certificate) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Since(c.checked) > recheck {
		c.checked = time.Now()
		if err := c.read(); err != nil {
			c.log.Error("the new certificate is not used", "error", err)
		}
	}
	return c.pair, nil
}

// Package serve is the process command "sidera serve": the pages and the
// worker (.specs/sidera-serve.md §6 and §7).
package serve

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/dihedron/sidera/internal/durability/dbos"
	"github.com/dihedron/sidera/internal/exitcode"
	"github.com/dihedron/sidera/internal/plugin"
	"github.com/dihedron/sidera/internal/serve/attest"
	"github.com/dihedron/sidera/internal/serve/notice"
	"github.com/dihedron/sidera/internal/serve/store"
	"github.com/dihedron/sidera/internal/serve/syslog"
	"github.com/dihedron/sidera/internal/serve/web"
	"github.com/dihedron/sidera/internal/serve/worker"
	"github.com/dihedron/sidera/pkg/metadata"
)

// Stdout and Stderr are where the command writes; tests replace them.
var (
	Stdout io.Writer = os.Stdout
	Stderr io.Writer = os.Stderr
)

const repository = "https://github.com/dihedron/sidera"

// Serve starts the server.
type Serve struct {
	Config      string `long:"config" value-name:"FILE" description:"Configuration of the server" default:"/etc/sidera/serve.yaml"`
	Role        string `long:"role" choice:"web" choice:"worker" description:"What this process does: web serves the pages, worker does the runs; both without it"`
	FirstUser   bool   `long:"first-user" description:"Make the first administrator, show the password, and end"`
	Development bool   `long:"dev" description:"Development mode, without a configuration: one process on this machine, local users, projects that are directories and need no approval"`
	State       string `long:"state" value-name:"URL" env:"SIDERA_DATABASE_URL" description:"With --dev: PostgreSQL database of the server and of its runs, as state.url of sidera.yaml; its password in SIDERA_DATABASE_PASSWORD"`
	Listen      string `long:"listen" value-name:"ADDRESS" default:"127.0.0.1:7433" description:"With --dev: address of the pages, on this machine only"`
	Runs        int    `long:"runs" value-name:"N" default:"4" description:"With --dev: runs that go on at once"`
	Child       bool   `long:"child" hidden:"yes" description:"Do the run that the standard input describes"`
	Attest      string `long:"attest" value-name:"SOCKET" description:"Be the workload attestor sidera of a SPIRE agent, which starts this: ask the worker at SOCKET which run a process is"`
}

func usage(text string) error { return exitcode.With(exitcode.Usage, errors.New(text)) }

// Execute serves until SIGINT or SIGTERM.
func (c *Serve) Execute(args []string) error {
	if c.Child {
		return worker.Child(os.Stdin, os.Stdout)
	}
	if len(args) > 0 {
		return usage("unexpected argument " + args[0])
	}
	if c.Attest != "" {
		attest.Main(c.Attest)
		return nil
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	context.AfterFunc(ctx, stop) // the second signal ends the process at once
	set, err := c.settings(ctx)
	if err != nil {
		return err
	}
	if c.FirstUser {
		return firstUser(ctx, set)
	}
	return c.serve(ctx, set)
}

// settings are those of the flags in development mode, and else those of the
// configuration file.
func (c *Serve) settings(ctx context.Context) (*settings, error) {
	if !c.Development {
		set, err := load(ctx, c.Config, c.Role)
		if errors.Is(err, fs.ErrNotExist) {
			err = fmt.Errorf("%w; to try the server out without a configuration: sidera serve --dev", err)
		}
		if err != nil {
			return nil, exitcode.With(exitcode.Usage, err)
		}
		return set, nil
	}
	switch {
	case c.Role != "" || c.FirstUser:
		return nil, usage("--role and --first-user are for a server with a configuration, not for --dev")
	case c.State == "":
		return nil, usage("no database: set SIDERA_DATABASE_URL, or give --state")
	case c.Runs < 1:
		return nil, usage("--runs: want at least 1")
	case !loopback(c.Listen):
		return nil, usage("--listen: the development mode listens on this machine only, such as 127.0.0.1:7433")
	}
	dir, err := stateDir()
	if err != nil {
		return nil, err
	}
	key, err := key(dir)
	if err != nil {
		return nil, err
	}
	return &settings{
		development: true, web: true, worker: true, listen: c.Listen,
		channels: []notice.Config{{Name: "log", Kind: notice.Log, At: "log"}},
		url:      c.State, password: os.Getenv("SIDERA_DATABASE_PASSWORD"), key: key, directory: filepath.Join(dir, "serve"), runs: c.Runs,
	}, nil
}

// loopback says whether an address to listen on is of this machine only.
func loopback(address string) bool {
	host, _, err := net.SplitHostPort(address)
	ip := net.ParseIP(host)
	return err == nil && (host == "localhost" || ip != nil && ip.IsLoopback())
}

// firstUser makes the first administrator, and shows the password to whoever
// started the command: the server itself writes to a log.
func firstUser(ctx context.Context, set *settings) error {
	s, err := set.open(ctx, nil)
	if err != nil {
		return err
	}
	defer s.Close()
	name := cmp.Or(set.emergency, "admin")
	password, err := s.FirstUser(ctx, store.DefaultAccount, name)
	if err != nil {
		return err
	}
	if password == "" {
		return errors.New("there are users already")
	}
	return showPassword(name, password)
}

func showPassword(name, password string) error {
	_, err := fmt.Fprintf(Stdout, "The first user is %s, with the password %s\nIt is not shown again, and must be changed at the first sign-in.\n", name, password)
	return err
}

// serve runs the roles that the settings name in this process, until ctx ends
// or the server fails. The order matters: in development mode, the port is
// taken before the first user is made, whose password is shown once and would
// be lost if the port were in use. At the end, requests have five seconds to
// finish, and the worker is waited for, so that its runs end in order.
func (c *Serve) serve(ctx context.Context, set *settings) error {
	log := slog.New(slog.NewTextHandler(Stderr, nil))
	self, err := os.Executable()
	if err != nil {
		return err
	}
	var audited func(string, store.Entry)
	if set.syslog != "" {
		sink, err := syslog.Dial(set.syslog)
		if err != nil {
			return err
		}
		defer func() { _ = sink.Close() }()
		audited = toSyslog(sink, log)
	}
	s, err := set.open(ctx, audited)
	if err != nil {
		return err
	}
	defer s.Close()
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	var channels *notice.Channels
	if set.worker {
		if channels, err = set.notices(ctx, log); err != nil {
			return err
		}
		defer channels.Close()
	}
	var processes *worker.Processes
	if set.worker && set.agent != "" {
		l, err := attest.Listen(set.attest)
		if err != nil {
			return fmt.Errorf("identity.attest: %w", err)
		}
		defer func() { _ = l.Close() }()
		processes = &worker.Processes{}
		answers := &attest.Server{Of: processes.Of, Log: log}
		go answers.Serve(l)
	}
	done := make(chan error, 1)
	work := func() {
		done <- worker.Run(ctx, worker.Options{
			Store: s, Account: store.DefaultAccount, Command: []string{self, "serve", "--child"}, AtOnce: set.runs,
			State: set.url, Password: set.password, Key: set.key, Dir: set.directory, Log: log, Stderr: Stderr,
			Allow: set.allow(), Keep: set.events, Notices: channels,
			Agent: set.agent, Processes: processes,
		})
	}
	if !set.web {
		log.Info("a worker without pages starts")
		work()
		return <-done
	}
	server, l, err := set.server(ctx, s, log)
	if err != nil {
		return err
	}
	if set.development {
		first, err := s.FirstUser(ctx, store.DefaultAccount, "admin")
		if err == nil && first != "" {
			err = showPassword("admin", first)
		}
		if err != nil {
			return errors.Join(err, l.Close())
		}
	}
	scheme := "http"
	if server.TLSConfig != nil {
		scheme = "https"
	}
	_, _ = fmt.Fprintf(Stdout, "sidera serves %s://%s\n", scheme, l.Addr())
	if set.worker {
		go work()
	} else {
		done <- nil
	}
	context.AfterFunc(ctx, func() {
		wait, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(wait)
	})
	if server.TLSConfig != nil {
		err = server.ServeTLS(l, "", "")
	} else {
		err = server.Serve(l)
	}
	stop()
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	return errors.Join(err, <-done)
}

// notices opens the channels for notices, and starts the plugins that have
// them.
func (set *settings) notices(ctx context.Context, log *slog.Logger) (*notice.Channels, error) {
	dir := ""
	if slices.ContainsFunc(set.channels, func(c notice.Config) bool { return c.Plugin != nil }) {
		var err error
		if dir, err = plugin.DataDir(); err != nil {
			return nil, err
		}
	}
	base := set.publicURL
	if base == "" { // in development
		base = "http://" + set.listen
	}
	c, err := notice.Open(ctx, notice.Options{Channels: set.channels, File: set.file, BaseURL: base, DataDir: dir, Packages: plugin.PackagesDir, Log: log})
	if err != nil && set.file != "" {
		err = exitcode.With(exitcode.Usage, err)
	}
	return c, err
}

// server is the web server of the pages, and the port that it listens on.
func (set *settings) server(ctx context.Context, s *store.Store, log *slog.Logger) (*http.Server, net.Listener, error) {
	for _, p := range set.providers {
		if err := s.KnowGroups(ctx, store.DefaultAccount, p.Name(), p.Allow()); err != nil {
			return nil, nil, err
		}
	}
	source, version := repository, "dev"
	if metadata.GitTag != "" {
		source, version = repository+"/tree/"+metadata.GitTag, metadata.GitTag
	}
	pages, err := web.New(web.Options{Store: s, Account: store.DefaultAccount, Development: set.development, Proxy: set.proxy, PublicURL: set.publicURL, Providers: set.providers, NoLocal: set.noLocal, Emergency: set.emergency, Version: version, Source: source, Identity: set.agent != "", Log: log})
	if err != nil {
		return nil, nil, err
	}
	// the requests end with ctx: one that follows a run would never do so
	server := &http.Server{Handler: pages, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, BaseContext: func(net.Listener) context.Context { return ctx },
		ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelWarn)}
	if set.certificate != "" {
		c := &certificate{cert: set.certificate, key: set.certificateKey, log: log}
		if err := c.read(); err != nil {
			return nil, nil, err
		}
		server.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: c.get}
	}
	l, err := net.Listen("tcp", set.listen)
	return server, l, err
}

// toSyslog sends the entries of the audit log to syslog, as JSON: what was
// denied or failed as a warning. A write that fails is logged, once until one
// works again, and changes nothing else: the entry is in the database.
func toSyslog(sink *syslog.Sink, log *slog.Logger) func(string, store.Entry) {
	var failing atomic.Bool
	return func(account string, e store.Entry) {
		b, err := json.Marshal(map[string]any{
			"account": account, "id": e.ID, "at": e.At.UTC().Format(time.RFC3339Nano), "actor": e.Actor, "source": e.Source,
			"action": e.Action, "object": e.Object, "result": e.Result,
		})
		if err == nil {
			err = sink.Write(e.Result != "ok", b)
		}
		if err == nil {
			failing.Store(false)
		} else if !failing.Swap(true) {
			log.Error("entries of the audit log do not reach syslog", "error", err)
		}
	}
}

// stateDir is where the server keeps its files.
func stateDir() (string, error) {
	dir := os.Getenv("XDG_STATE_HOME")
	if !filepath.IsAbs(dir) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(dir, "sidera"), nil
}

// key is what seals the records of runs. The first start makes it, in a file
// of dir: without it, no run can be resumed.
func key(dir string) ([]byte, error) {
	file := filepath.Join(dir, "serve.key")
	if err := os.MkdirAll(dir, 0o700); err != nil { //nolint:gosec // the user's own state directory
		return nil, err
	}
	raw := make([]byte, dbos.KeySize)
	_, _ = rand.Read(raw)                                                 // never fails
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // a fixed name in the user's directory
	if err == nil {
		_, err = f.WriteString(base64.StdEncoding.EncodeToString(raw) + "\n")
		return raw, errors.Join(err, f.Close())
	}
	if !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	info, err := os.Stat(file) //nolint:gosec // as above
	if err != nil {
		return nil, err
	}
	if info.Mode().Perm()&0o077 != 0 && runtime.GOOS != "windows" {
		return nil, fmt.Errorf("%s: others can read it: chmod 600", file)
	}
	b, err := os.ReadFile(file) //nolint:gosec // as above
	if err != nil {
		return nil, err
	}
	if raw, err = base64.StdEncoding.DecodeString(strings.TrimSpace(string(b))); err != nil || len(raw) != dbos.KeySize {
		return nil, fmt.Errorf("%s: want %d bytes in base64", file, dbos.KeySize)
	}
	return raw, nil
}

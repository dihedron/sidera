// Package serve is the process command "sidera serve": the pages and the
// worker (.specs/sidera-serve.md §6 and §7).
package serve

import (
	"context"
	"crypto/rand"
	"encoding/base64"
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
	"strings"
	"syscall"
	"time"

	"github.com/dihedron/sidera/internal/durability/dbos"
	"github.com/dihedron/sidera/internal/exitcode"
	"github.com/dihedron/sidera/internal/serve/store"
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
	Development bool   `long:"dev" description:"Development mode, the only one yet: one process on this machine, local users, projects that are directories and need no approval"`
	State       string `long:"state" value-name:"URL" env:"SIDERA_DATABASE_URL" description:"PostgreSQL database of the server and of its runs, as state.url of sidera.yaml; its password in SIDERA_DATABASE_PASSWORD"`
	Listen      string `long:"listen" value-name:"ADDRESS" default:"127.0.0.1:7433" description:"Address of the pages, on this machine only"`
	Runs        int    `long:"runs" value-name:"N" default:"4" description:"Runs that go on at once"`
	Child       bool   `long:"child" hidden:"yes" description:"Do the run that the standard input describes"`
}

func usage(text string) error { return exitcode.With(exitcode.Usage, errors.New(text)) }

// Execute serves until SIGINT or SIGTERM.
func (c *Serve) Execute(args []string) error {
	if c.Child {
		return worker.Child(os.Stdin, os.Stdout)
	}
	switch {
	case len(args) > 0:
		return usage("unexpected argument " + args[0])
	case !c.Development:
		return usage("only the development mode is there yet: sidera serve --dev")
	case c.State == "":
		return usage("no database: set SIDERA_DATABASE_URL, or give --state")
	case c.Runs < 1:
		return usage("--runs: want at least 1")
	}
	host, _, err := net.SplitHostPort(c.Listen)
	if ip := net.ParseIP(host); err != nil || host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return usage("--listen: the development mode listens on this machine only, such as 127.0.0.1:7433")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	context.AfterFunc(ctx, stop) // the second signal ends the process at once
	return c.serve(ctx)
}

// serve runs the web pages and the worker of the development mode in this
// process, until ctx ends or the server fails. The order matters: the port is
// taken before the first user is made, whose password is shown once and would
// be lost if the port were in use. At the end, requests have five seconds to
// finish, and the worker is waited for, so that its runs end in order.
func (c *Serve) serve(ctx context.Context) error {
	log := slog.New(slog.NewTextHandler(Stderr, nil))
	dir, err := stateDir()
	if err != nil {
		return err
	}
	key, err := key(dir)
	if err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	password := os.Getenv("SIDERA_DATABASE_PASSWORD")
	s, err := store.Open(ctx, c.State, password)
	if err != nil {
		return err
	}
	defer s.Close()
	source, version := repository, "dev"
	if metadata.GitTag != "" {
		source, version = repository+"/tree/"+metadata.GitTag, metadata.GitTag
	}
	pages, err := web.New(web.Options{Store: s, Account: store.DefaultAccount, Development: true, Version: version, Source: source, Log: log})
	if err != nil {
		return err
	}
	// before the first user, whose password is shown once
	l, err := net.Listen("tcp", c.Listen)
	if err != nil {
		return err
	}
	first, err := s.FirstUser(ctx, store.DefaultAccount, "admin")
	if err != nil {
		return errors.Join(err, l.Close())
	}
	if first != "" {
		_, _ = fmt.Fprintf(Stdout, "The first user is admin, with the password %s\nIt is not shown again, and must be changed at the first sign-in.\n", first)
	}
	_, _ = fmt.Fprintf(Stdout, "sidera serves http://%s\n", l.Addr())

	ctx, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	go func() {
		done <- worker.Run(ctx, worker.Options{
			Store: s, Account: store.DefaultAccount, Command: []string{self, "serve", "--child"}, AtOnce: c.Runs,
			State: c.State, Password: password, Key: key, Dir: filepath.Join(dir, "serve"), Log: log, Stderr: Stderr,
		})
	}()
	// the requests end with ctx: one that follows a run would never do so
	server := &http.Server{Handler: pages, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, BaseContext: func(net.Listener) context.Context { return ctx },
		ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelWarn)}
	context.AfterFunc(ctx, func() {
		wait, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(wait)
	})
	err = server.Serve(l)
	stop()
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	return errors.Join(err, <-done)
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

// Package sdktest is the conformance harness of the plugin SDK (spec §6): it
// simulates an operation, then runs it twice with the real engine, against a
// test container, and fails if the simulation changed something or the
// second run reports a change. It fails too if the plugin reports a request with
// a secret that the call gave it.
package sdktest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.starlark.net/starlark"

	"github.com/dihedron/sidera/internal/event"
	"github.com/dihedron/sidera/internal/fleet"
	"github.com/dihedron/sidera/internal/lang"
	"github.com/dihedron/sidera/internal/plugin"
	"github.com/dihedron/sidera/internal/remote"
	"github.com/dihedron/sidera/internal/secret"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
	"github.com/dihedron/sidera/pkg/sdk"
)

// Target is what operations on hosts act on; Shell is one.
type Target = plugin.Transport

// Idempotent checks the contract of an idempotent operation: a simulation
// (check mode) predicts a change and makes none, so the first run still
// changes something, and the second run changes nothing. call is the
// operation call as a course writes it, with h as the host:
//
//	sdktest.Idempotent(t, p, sdktest.Shell{Argv: []string{"docker", "exec", "-i", "debian"}},
//		`file.content(h, path = "/etc/motd", data = "hello")`)
func Idempotent(t testing.TB, p *sdk.Plugin, target Target, call string) {
	t.Helper()
	if err := idempotent(t.Context(), t.TempDir(), p, target, call); err != nil {
		t.Fatalf("%s: %v", call, err)
	}
}

// Requests runs call once and gives what the plugin reports of the requests
// that it makes, in their order: for each, the JSON of what the engine records.
// It fails if one of them has a secret that the call was given.
func Requests(t testing.TB, p *sdk.Plugin, target Target, call string) []string {
	t.Helper()
	seen := &events{}
	if _, err := run(t.Context(), t.TempDir(), p, target, call, "apply", seen); err != nil {
		t.Fatalf("%s: %v", call, err)
	}
	return seen.requests()
}

// idempotent runs the call three times: a simulation, which must predict a
// change and make none; an apply, which must change something; and another,
// which must not.
func idempotent(ctx context.Context, dir string, p *sdk.Plugin, target Target, call string) error {
	changed, err := once(ctx, dir, p, target, call, "check")
	switch {
	case err != nil:
		return fmt.Errorf("simulation: %w", err)
	case !changed:
		return errors.New("the simulation predicts no change: start from a state that needs the change")
	}
	for i, want := range []bool{true, false} {
		changed, err := once(ctx, dir, p, target, call, "apply")
		switch {
		case err != nil:
			return fmt.Errorf("run %d: %w", i+1, err)
		case want && !changed:
			return errors.New("the first run changed nothing after the simulation: Check made the change")
		case !want && changed:
			return errors.New("not idempotent: the second run reports a change")
		}
	}
	return nil
}

// once runs call in a course of its own, in mode, and says whether it
// reports a change.
func once(ctx context.Context, dir string, p *sdk.Plugin, target Target, call, mode string) (bool, error) {
	return run(ctx, dir, p, target, call, mode, &events{})
}

// run is once, which leaves the events in seen.
func run(ctx context.Context, dir string, p *sdk.Plugin, target Target, call, mode string, seen *events) (bool, error) {
	// nothing is masked here: what the plugin reports of its requests must not
	// have a secret that it was given (.specs/sidera-plugin-requests.md §8)
	set, err := plugin.Embed(ctx, p, plugin.Options{Transport: target, Events: event.NewBus("20261230T000000Z-sdktest", nil, nil, seen)})
	if err != nil {
		return false, err
	}
	defer set.Close()
	var src strings.Builder
	for _, ns := range p.Namespaces {
		fmt.Fprintf(&src, "load(%q, %q)\n", "@op//"+ns.Name, ns.Name)
	}
	fmt.Fprintf(&src, "def main(ctx):\n    h = ctx.fleet.host(\"target\")\n    return (%s).changed\n", call)
	// a test file: it tests an operation, not a module, so it answers for
	// no TOOLS (.specs/sidera-module-tools.md)
	file := filepath.Join(dir, "main_test.star")
	if err := os.WriteFile(file, []byte(src.String()), 0o600); err != nil {
		return false, err
	}
	b := fleet.NewBuilder()
	if err := b.AddHost(fleet.Spec{Name: "target"}); err != nil {
		return false, err
	}
	inv, err := b.Build()
	if err != nil {
		return false, err
	}
	l, err := lang.NewLoader(lang.LoaderOptions{Root: dir, Ops: set.Ops})
	if err != nil {
		return false, err
	}
	defer func() { _ = l.Close() }()
	prog, err := lang.Load(l, file, "")
	if err != nil {
		return false, err
	}
	var mu sync.Mutex
	var given []string
	protect := func(v string) { mu.Lock(); defer mu.Unlock(); given = append(given, v) }
	v, err := prog.Run(ctx, lang.RunOptions{Mode: mode, Now: time.Now(), Fleet: inv, Resolve: secret.Resolver{Root: dir}.Resolve, Protect: protect})
	if err != nil {
		return false, err
	}
	return v == starlark.True, seen.leak(given)
}

// Shell is a target reached by a command that runs its arguments there, such
// as {"docker", "exec", "-i", NAME} or {"lxc", "exec", NAME, "--"}; without
// one, the target is this machine. Scriptlets run as they do over SSH, srlib
// included, but _become is ignored: choose the user in Argv.
type Shell struct{ Argv []string }

var _ Target = Shell{}

// target runs the scripts of the engine through the command of s, in place of
// SSH.
func (s Shell) target() *remote.Target {
	return &remote.Target{Run: func(ctx context.Context, command string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
		argv := append(append([]string{}, s.Argv...), "sh", "-c", command)
		c := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // a test runs the command it was given
		c.Stdin, c.Stdout, c.Stderr = stdin, stdout, stderr
		apart(c)
		err := c.Run()
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() >= 0 {
			return exit.ExitCode(), nil
		}
		return 0, err
	}}
}

// Exec runs a scriptlet.
func (s Shell) Exec(ctx context.Context, _ *fleet.Host, _ string, r *pluginv1.ExecRequest) (*pluginv1.ExecResponse, error) {
	return s.target().Exec(ctx, "", r)
}

// Put writes a file atomically.
func (s Shell) Put(ctx context.Context, _ *fleet.Host, _ string, f *pluginv1.PutHeader, data io.Reader) error {
	return s.target().Put(ctx, "", f, data)
}

// Get reads a file.
func (s Shell) Get(ctx context.Context, _ *fleet.Host, _, path string, w io.Writer) error {
	return s.target().Get(ctx, "", path, w)
}

// Features looks the names up in the PATH.
func (s Shell) Features(ctx context.Context, _ *fleet.Host, names []string) (map[string]string, error) {
	return s.target().Features(ctx, names)
}

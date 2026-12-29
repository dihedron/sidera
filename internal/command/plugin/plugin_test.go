package plugin

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	showconfig "github.com/dihedron/sidera/internal/command/config"
	"github.com/dihedron/sidera/internal/command/course"
	"github.com/dihedron/sidera/internal/command/fleet"
	"github.com/dihedron/sidera/internal/command/operation"
	"github.com/dihedron/sidera/internal/config"
	"github.com/dihedron/sidera/internal/exitcode"
	"github.com/dihedron/sidera/internal/plugin"
	"github.com/dihedron/sidera/pkg/metadata"
	"github.com/dihedron/sidera/pkg/sdk"
	"golang.org/x/crypto/ssh"
)

type in struct {
	Text  string     `sidera:"text,default=hi" doc:"what to\nsay"`
	Token sdk.Secret `sidera:"token,required"`
}

type out struct {
	Text string `sidera:"text"`
}

type settings struct {
	Prefix string     `sidera:"prefix,required"`
	Key    sdk.Secret `sidera:"key"`
}

type source struct {
	Host    string `sidera:"host,default=listed"`
	HostKey string `sidera:"host_key"`
}

// words serves the secret backend "say": the value of x is w0rd-x.
type words struct{}

func (words) Backends() []string { return []string{"say"} }

func (words) Resolve(_ context.Context, _, location string) ([]byte, string, error) {
	return []byte("w0rd-" + location), "", nil
}

func (words) Release(context.Context, []string) error { return nil }

// The test binary is the plugin too (see internal/plugin).
func TestMain(m *testing.M) {
	if os.Getenv(sdk.Handshake.MagicCookieKey) == "" {
		os.Exit(m.Run())
	}
	prefix := ""
	apply := func(_ sdk.Ctx, i in, _ sdk.Plan[out]) (out, error) {
		if i.Text == "fail" {
			return out{}, sdk.Errorf("denied", "bad token %s", string(i.Token))
		}
		return out{prefix + i.Text + " " + string(i.Token)}, nil
	}
	sdk.Serve(&sdk.Plugin{
		Config: sdk.Settings[settings](func(_ context.Context, s settings) error {
			prefix = s.Prefix + " " + string(s.Key) + " "
			return nil
		}),
		Name: "say", Version: "0.1.0", Sidera: "[0.1.0,)",
		Secrets: words{},
		Fleet: sdk.FleetList[source](func(_ context.Context, s source) (*sdk.Fleet, error) {
			return &sdk.Fleet{Hosts: []sdk.FleetHost{{Name: s.Host, Address: "127.0.0.1", Port: 1, HostKeys: s.HostKey}}}, nil
		}),
		Namespaces: []sdk.Namespace{{
			Name:    "say",
			Connect: sdk.Endpoint[int, struct{}]{Connect: func(context.Context, struct{}) (int, error) { return 0, nil }},
			Operations: []sdk.Operation{
				sdk.LocalOp[in, out]{Name: "say", Doc: "Say it", Timeout: time.Minute, Apply: apply},
				sdk.TargetOp[in, out]{Name: "there", RequiresBecome: true, HostConcurrent: true, Effect: sdk.Ensures,
					Check: func(sdk.Ctx, sdk.Host, in) (sdk.Plan[out], error) { return sdk.Plan[out]{}, nil },
					Apply: func(sdk.Ctx, sdk.Host, in, sdk.Plan[out]) (out, error) { return out{}, nil }},
			},
		}},
	})
}

var mainSrc = testFile("main.star")

// TestCommands walks through a project: install, list, show, run.
func TestCommands(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("SR_TEST_TOKEN", "t0k3n-value")
	var b bytes.Buffer
	Stdout, operation.Stdout, course.Stdout, fleet.Stdout, showconfig.Stdout = &b, &b, &b, &b, &b
	t.Cleanup(func() {
		Stdout, operation.Stdout, course.Stdout, fleet.Stdout, showconfig.Stdout = os.Stdout, os.Stdout, os.Stdout, os.Stdout, os.Stdout
	})
	type command interface{ Execute([]string) error }
	ok := func(c command, want ...string) {
		t.Helper()
		b.Reset()
		if err := c.Execute(nil); err != nil {
			t.Fatalf("%T: %v\n%s", c, err, b.String())
		}
		for _, w := range want {
			if !strings.Contains(b.String(), w) {
				t.Errorf("%T: no %q in\n%s", c, w, b.String())
			}
		}
	}
	fails := func(c command, code int, want string) {
		t.Helper()
		b.Reset()
		err := c.Execute(nil)
		if exitcode.Of(err) != code || err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%T: %v (%d), want %s (%d)", c, err, exitcode.Of(err), want, code)
		}
	}
	install := func(name, file string) *Install {
		c := &Install{}
		c.Args.Plugin, c.Args.File = name, file
		return c
	}

	ok(&List{}, "std", "built in")
	fails(install("say", exe), exitcode.Usage, "want NAME@VERSION")
	fails(install("say@9.9.9", exe), exitcode.Failed, "says it is say 0.1.0")
	ok(install("say@0.1.0", exe), "installed say 0.1.0")
	ok(&List{}, "say", "0.1.0", "ok", "env, file")
	if !regexp.MustCompile(`say\s+0\.1\.0\s+ok\s+\[0\.1\.0,\)\s+say\n`).MatchString(b.String()) {
		t.Errorf("no backend say in\n%s", b.String())
	}
	ok(&Lock{}, "nothing to pin")

	// from a package of the operating system
	was := packages
	packages = t.TempDir()
	t.Cleanup(func() { packages = was })
	fails(install("say", ""), exitcode.Failed, "install the package sidera-say-plugin")
	put := func(name, version string) {
		t.Helper()
		path := plugin.Binary(packages, name, version)
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.Symlink(exe, path)); err != nil {
			t.Fatal(err)
		}
	}
	put("say", "0.1.0")
	ok(&List{}, "say")
	if strings.Contains(b.String(), "packaged") {
		t.Errorf("a plugin that is pinned is listed twice:\n%s", b.String())
	}
	fails(install("say@0.2.0", ""), exitcode.Failed, "the package has version 0.1.0, not 0.2.0")
	fails(install("say@", ""), exitcode.Usage, "say")
	locked, err := os.ReadFile(plugin.Lockfile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plugin.Lockfile, bytes.ReplaceAll(locked, []byte("0.1.0"), []byte("0.0.9")), 0o600); err != nil {
		t.Fatal(err)
	}
	ok(&List{}, "0.0.9", "packaged")
	ok(install("say", ""), "installed say 0.1.0 and pinned it in sidera.lock in place of 0.0.9\nsha256 ")
	if again, err := os.ReadFile(plugin.Lockfile); err != nil || !bytes.Equal(again, locked) {
		t.Errorf("the package gives another pin than the file: %s, %v", again, err)
	}
	ok(install("say@0.1.0", ""), "installed say 0.1.0 and pinned it in sidera.lock\n")
	// the newest one is not what its path says, and is not pinned
	put("say", "0.10.0")
	put("say", "0.9.0")
	fails(install("say", ""), exitcode.Failed, "says it is say 0.1.0")
	if again, err := os.ReadFile(plugin.Lockfile); err != nil || !bytes.Equal(again, locked) {
		t.Errorf("a wrong plugin changed the lockfile: %s, %v", again, err)
	}
	if err := os.Remove(plugin.Lockfile); err != nil {
		t.Fatal(err)
	}
	lock := &Lock{}
	lock.Args.Plugins = []string{"say@0.1.0"}
	ok(lock, "say 0.1.0 "+plugin.Platform)
	lock.Args.Plugins = []string{"nope@0.1.0"}
	fails(lock, exitcode.Failed, "not installed")
	lock.Args.Plugins = []string{"nope"}
	fails(lock, exitcode.Usage, "want NAME@VERSION")

	ok(&operation.List{}, "cmd.run", "say.say", "say.connect", "connect", "local", "Say it")
	show := &operation.Show{}
	for name, want := range map[string][]string{
		"say.say":     {"say.say (local, plugin say)", "acts, timeout 1m0s", "token", "secret", `what to say (default "hi")`, "Output:"},
		"say.there":   {"ensures, needs _become, may run next to"},
		"say.connect": {"(connect, plugin say)"},
	} {
		show.Args.Name = name
		ok(show, want...)
	}
	show.Args.Name = "nope"
	fails(show, exitcode.Failed, "no operation")

	if err := os.WriteFile("main.star", []byte(mainSrc), 0o600); err != nil {
		t.Fatal(err)
	}
	// the plugin needs a setting: installing it did not, running it does
	fails(&fleet.Show{Fleet: []string{"plugin:say"}}, exitcode.Usage, "plugins.say: missing field prefix")
	yaml := "fleet: [plugin:say]\nop_timeout: 30s\nplugins:\n  say:\n    prefix: no\n    key: env:SR_TEST_KEY\n"
	if err := os.WriteFile(config.File, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SR_TEST_KEY", "k3y-value")
	ok(&showconfig.Show{}, "forks", "default", "op_timeout", "30s", "sidera.yaml:2", "plugins.say.prefix", "no ", "env:SR_TEST_KEY", "sources.say.host", "listed")
	ok(&showconfig.Show{Output: "json"}, `"name": "plugins.say.key"`, `"origin": "sidera.yaml:6"`)
	ok(&fleet.Show{}, "listed 127.0.0.1 port 1")
	run := func(target string, params ...string) *course.Apply {
		c := &course.Apply{Params: params, Timeout: "1m", OpTimeout: "1m", Dir: "runs", Output: "json"}
		c.Args.Course = target
		return c
	}
	ok(run("main.star"), `"hosts":["listed"]`, `"text":"no *** hello ***"`, `"op_timeout":"1m0s"`)
	if strings.Contains(b.String(), "t0k3n-value") || strings.Contains(b.String(), "k3y-value") {
		t.Errorf("the token is in the output:\n%s", b.String())
	}
	if m, err := os.ReadDir("runs"); err != nil || len(m) != 1 {
		t.Fatalf("%v, %v", m, err)
	} else if p, err := os.ReadFile("runs/" + m[0].Name() + "/plugins.json"); err != nil || !strings.Contains(string(p), `"sha256"`) {
		t.Errorf("plugins.json: %s, %v", p, err)
	}
	// a plugin's secret, masked like the others
	ok(run("main.star:word"), `"no *** w ***"`)
	if strings.Contains(b.String(), "w0rd-w") {
		t.Errorf("the secret is in the output:\n%s", b.String())
	}
	// the error goes to the terminal, not through the event bus
	fails(run("main.star", "text=fail"), exitcode.Failed, "bad token ***")
	fails(run("main.star:reach"), exitcode.Failed, "host listed: cmd.run: dial tcp 127.0.0.1:1")
	lint := &course.Preflight{}
	lint.Args.Course = "main.star"
	ok(lint, "ok", "@op//say")

	// Versions that do not fit (.specs/sidera-versions.md §4): each command
	// says all that is wrong, and the plugin gets no settings: the key that
	// they need is not even looked up.
	if err := os.WriteFile("old.star", []byte(strings.Replace(mainSrc, "[0.1.0,0.2.0)", "[0.2.0,)", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("old_test.star", []byte("load(\"//old.star\", \"main\")\n\ndef test_x(ctx):\n    pass\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const needs = "old.star needs plugin say [0.2.0,): sidera.lock has 0.1.0"
	old := &course.Preflight{}
	old.Args.Course = "old.star"
	tests := &course.Test{Timeout: "1m"}
	sim := &course.Simulate{Apply: *run("old.star")}
	for _, c := range []command{run("old.star"), sim, old, tests} {
		fails(c, exitcode.Usage, needs)
	}
	metadata.Version = "0.0.9"
	t.Cleanup(func() { metadata.Version = "0.0.0" })
	if err := os.Unsetenv("SR_TEST_KEY"); err != nil {
		t.Fatal(err)
	}
	const both = "versions that do not fit together:\n  plugin say 0.1.0 needs sidera [0.1.0,): this is 0.0.9\n  old.star needs sidera [0.1.0,): this is 0.0.9\n  " + needs
	for _, c := range []command{run("old.star"), sim, old, tests} {
		fails(c, exitcode.Usage, both)
	}
	fails(run("old.star"), exitcode.Usage, both)
	if !strings.Contains(b.String(), `"error_kind":"incompatible"`) {
		t.Errorf("no kind in\n%s", b.String())
	}
	before, err := os.ReadFile(plugin.Lockfile)
	if err != nil {
		t.Fatal(err)
	}
	relock := &Lock{}
	relock.Args.Plugins = []string{"say@0.1.0"}
	for _, c := range []command{&fleet.Show{}, install("say@0.1.0", exe), relock} {
		fails(c, exitcode.Usage, "plugin say 0.1.0 needs sidera [0.1.0,): this is 0.0.9")
	}
	if after, err := os.ReadFile(plugin.Lockfile); err != nil || !bytes.Equal(before, after) {
		t.Errorf("the lockfile changed: %s, %v", after, err)
	}
	ok(&List{}, "does not work with this sidera", "[0.1.0,)")
	metadata.Version = "0.1.0"
	t.Setenv("SR_TEST_KEY", "k3y-value")
	ok(run("main.star"), `"hosts":["listed"]`)
	metadata.Version = "0.0.0"
	inv := &fleet.Show{Fleet: []string{"plugin:say"}}
	ok(inv, "listed")
	inv.Fleet = []string{"plugin:nope"}
	fails(inv, exitcode.Usage, `no plugin "nope"`)

	// a fleet source supplies the host's keys (spec §5)
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	keyed := func(k string) {
		t.Helper()
		y := yaml + "sources:\n  say:\n    host_key: " + strconv.Quote(k) + "\n"
		if err := os.WriteFile(config.File, []byte(y), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	keyed("# the host\n" + string(ssh.MarshalAuthorizedKey(key)))
	ok(&fleet.Show{}, "host_key "+ssh.FingerprintSHA256(key)+" from plugin say")
	ok(&fleet.Show{Output: "json"}, `"host_keys_from": "plugin say"`)
	keyed("not a key")
	fails(&fleet.Show{}, exitcode.Usage, "plugin say: host listed: host_key line 1: not a public key")

	if err := os.WriteFile(config.File, []byte("plugins: {sya: {}}"), 0o600); err != nil {
		t.Fatal(err)
	}
	fails(&showconfig.Show{}, exitcode.Usage, "plugins.sya: the project has no such plugin")
	if err := os.WriteFile(config.File, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	fails(&showconfig.Show{}, exitcode.Usage, "want settings")
	fails(run("main.star"), exitcode.Usage, "want settings")
	fails(inv, exitcode.Usage, "want settings")
	if err := os.Remove(config.File); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(plugin.Lockfile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	fails(&List{}, exitcode.Usage, plugin.Lockfile)
	fails(&operation.List{}, exitcode.Usage, plugin.Lockfile)
	fails(show, exitcode.Usage, plugin.Lockfile)
	fails(run("main.star"), exitcode.Usage, plugin.Lockfile)
	fails(lint, exitcode.Usage, plugin.Lockfile)
	fails(inv, exitcode.Usage, plugin.Lockfile)
}

package std_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dihedron/sidera/internal/event"
	"github.com/dihedron/sidera/internal/fleet"
	"github.com/dihedron/sidera/internal/lang"
	"github.com/dihedron/sidera/internal/plugin"
	"github.com/dihedron/sidera/internal/secret"
	"github.com/dihedron/sidera/internal/std"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
	"github.com/dihedron/sidera/pkg/sdk/sdktest"
)

// bench runs courses against this machine.
type bench struct {
	t      *testing.T
	env    std.Env
	work   string // what the courses call W
	bus    *event.Bus
	mode   string // of the runs; empty applies
	secret []byte // of the runs; empty draws one for each
}

func newBench(t *testing.T) *bench {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil || os.Getuid() < 0 {
		t.Skip("no POSIX sh here")
	}
	return &bench{t: t, bus: event.NewBus("", nil, nil), env: std.Env{Version: "1.0.0", Root: t.TempDir(), RunDir: t.TempDir()}, work: t.TempDir()}
}

// prelude is ahead of every body: h is the host and W the work directory.
var prelude = testFile("prelude.star")

// eval gives the values of the expressions, as Starlark prints them.
func (b *bench) eval(exprs ...string) string {
	b.t.Helper()
	v, err := b.course(sdktest.Shell{}, exprs...)
	if err != nil {
		b.t.Fatal(err)
	}
	return v
}

func (b *bench) course(target sdktest.Target, exprs ...string) (string, error) {
	b.t.Helper()
	set, err := plugin.Embed(b.t.Context(), std.Plugin(b.env), plugin.Options{Transport: target, Events: b.bus})
	if err != nil {
		return "", err
	}
	defer set.Close()
	file := filepath.Join(b.env.Root, "main.star")
	if err := os.WriteFile(file, []byte(strings.NewReplacer(`"WORK"`, strconv.Quote(b.work), "EXPRS", strings.Join(exprs, ",\n        ")).Replace(prelude)), 0o600); err != nil {
		return "", err
	}
	l, err := lang.NewLoader(lang.LoaderOptions{Root: b.env.Root, Ops: set.Ops})
	if err != nil {
		return "", err
	}
	defer func() { _ = l.Close() }()
	p, err := lang.Load(l, file, "")
	if err != nil {
		return "", err
	}
	inv, err := fleet.NewBuilder().Build()
	if err != nil {
		return "", err
	}
	v, err := p.Run(b.t.Context(), lang.RunOptions{Mode: b.mode, Secret: b.secret, Fleet: inv, Now: time.Now(), Resolve: secret.Resolver{Root: b.env.Root}.Resolve})
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(v.String()), nil
}

func (b *bench) want(want string, exprs ...string) {
	b.t.Helper()
	if got := b.eval(exprs...); got != want {
		b.t.Errorf("%s\ngot  %s\nwant %s", strings.Join(exprs, "\n"), got, want)
	}
}

func (b *bench) write(name, data string) {
	b.t.Helper()
	if err := os.WriteFile(filepath.Join(b.work, name), []byte(data), 0o600); err != nil {
		b.t.Fatal(err)
	}
}

func (b *bench) has(name, data string) {
	b.t.Helper()
	got, err := os.ReadFile(filepath.Join(b.work, name))
	if err != nil || string(got) != data {
		b.t.Errorf("%s: %q, %v; want %q", name, got, err, data)
	}
}

// twice checks that the first run changes something and the second nothing.
func (b *bench) twice(call string) {
	b.t.Helper()
	sdktest.Idempotent(b.t, std.Plugin(b.env), sdktest.Shell{}, strings.ReplaceAll(call, "W/", b.work+"/"))
}

func TestCmd(t *testing.T) {
	b := newBench(t)
	if err := os.WriteFile(filepath.Join(b.env.Root, "job.sh"), []byte("echo \"$1 $X\"\nsr_have sh\nexit 3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := func(call string) string {
		return `(lambda r: (r.exit_code, r.stdout, r.stderr))(` + call + `.out)`
	}
	failed := func(call string) string {
		return `(lambda e: (e.kind, e.message))(attempt(` + call + `).error)`
	}
	b.want(`[True, (0, "a  b $HOME -n\n", ""), (0, "in", ""), (0, "/\n", ""), (1, "", ""), (0, "1 2\n", "")]`,
		`cmd.run(h, argv = ["true"]).changed`,
		out(`cmd.run(h, argv = ["echo", "a  b", "$HOME", "-n"])`),
		out(`cmd.run(h, argv = ["cat"], stdin = b"in")`),
		out(`cmd.run(h, argv = ["pwd"], dir = "/")`),
		out(`cmd.run(h, argv = ["false"], ok_codes = [0, 1])`),
		out(`cmd.run(h, argv = ["awk", "BEGIN { print ENVIRON[\"A\"], ENVIRON[\"B\"] }"], env = {"A": "1", "B": "2"})`))
	b.want(`[("exit_code", "awk: exit code 9: oops"), ("exit_code", "false: exit code 1"), ("exit_code", "true: exit code 0"), ("invalid_argument", "argv: no command"), "exit_code"]`,
		failed(`cmd.run, h, argv = ["awk", "BEGIN { print \"oops\" > \"/dev/stderr\"; exit 9 }"]`),
		failed(`cmd.run, h, argv = ["false"], ok_codes = [2]`),
		failed(`cmd.run, h, argv = ["true"], ok_codes = [2]`),
		failed(`cmd.run, h, argv = []`),
		`kind(cmd.run, h, argv = ["true"], dir = "/no/such/dir")`)
	b.want(`[(0, "x y\n/\n", "e\n"), (0, "in", ""), ("exit_code", "script: exit code 1"), (3, "a v\n", ""), "local_file", (0, "hi\n", ""), ("exit_code", "raw: exit code 2")]`,
		out(`cmd.sh(h, script = "echo $1\npwd\necho e >&2", args = ["x y"], dir = "/")`),
		out(`cmd.sh(h, script = "cat", stdin = b"in")`),
		failed(`cmd.sh, h, script = "false\necho not reached"`),
		out(`cmd.sh(h, src = "job.sh", args = ["a"], env = {"X": "v"}, ok_codes = [3])`),
		`kind(cmd.sh, h, src = "none.sh")`,
		out(`cmd.raw(h, line = "echo hi")`),
		failed(`cmd.raw, h, line = "exit 2"`))
}

func TestCmdEnsure(t *testing.T) {
	b := newBench(t)
	b.twice(`cmd.ensure(h, check = "test -e $1", script = "touch $1", args = ["W/made"])`)
	if err := os.WriteFile(filepath.Join(b.env.Root, "pw"), []byte("hush\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	b.twice(`cmd.ensure(h, check = "test \"$(cat $1 2>/dev/null)\" = \"$A:$P\"", script = "printf %s \"$A:$P\" > $1", args = ["W/env"], env = {"A": "a"}, secret_env = {"P": secret("file:` + b.env.Root + `/pw")})`)
	b.has("env", "a:hush")
	b.want(`[(False, "x\n"), "exit_code", ("exit_code", "check, after the script: exit code 1"), "exit_code"]`,
		`(lambda r: (r.changed, r.out.stdout))(cmd.query(h, script = "echo $1", args = ["x"]))`,
		`kind(cmd.query, h, script = "false")`,
		`(lambda e: (e.kind, e.message))(attempt(cmd.ensure, h, check = "false", script = "true").error)`,
		`kind(cmd.ensure, h, check = "false", script = "false")`)
}

func TestCmdSource(t *testing.T) {
	b := newBench(t)
	for name, text := range map[string]string{
		"made.sh":  "there() { test -e \"$1\"; }\ncheck() {\n\tthere \"$1\"\n}\napply() {\n\ttouch \"$1\"\n}", // no newline at the end
		"never.sh": "check() { echo no >&2; false; }\napply() { :; }\n",
		"bad.sh":   "check() { false; }\napply() { exit 3; }\n",
		"half.sh":  "check() { false; }\n",
		"look.sh":  "echo \"$1\"\nexit 3\n",
	} {
		if err := os.WriteFile(filepath.Join(b.env.Root, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	b.twice(`cmd.ensure(h, src = "made.sh", args = ["W/a b"])`)
	failed := func(call string) string {
		return `(lambda e: (e.kind, e.message))(attempt(` + call + `).error)`
	}
	b.want(`[("exit_code", "never.sh: check, after apply: exit code 1: no"), ("exit_code", "bad.sh: exit code 3"), ("invalid_argument", "half.sh: want a script that defines the functions check and apply"), "local_file", (False, "x\n"), ("exit_code", "look.sh: exit code 3")]`,
		failed(`cmd.ensure, h, src = "never.sh"`),
		failed(`cmd.ensure, h, src = "bad.sh"`),
		failed(`cmd.ensure, h, src = "half.sh"`),
		`kind(cmd.ensure, h, src = "none.sh")`,
		`(lambda r: (r.changed, r.out.stdout))(cmd.query(h, src = "look.sh", args = ["x"], ok_codes = [3]))`,
		failed(`cmd.query, h, src = "look.sh", args = [""]`))
	b.want(`["invalid_argument", "invalid_argument", "invalid_argument", "invalid_argument", "invalid_argument"]`,
		`kind(cmd.sh, h)`,
		`kind(cmd.query, h, script = "true", src = "look.sh")`,
		`kind(cmd.ensure, h)`,
		`kind(cmd.ensure, h, check = "true")`,
		`kind(cmd.ensure, h, check = "true", src = "made.sh")`)
}

func TestFileContent(t *testing.T) {
	b := newBench(t)
	b.twice(`file.content(h, path = "W/a", data = "one\ntwo\n")`)
	b.has("a", "one\ntwo\n")
	b.want(fmt.Sprintf(`["--- %[1]s\n+++ %[1]s\n@@ -1,2 +1,2 @@\n one\n-two\n+2\n", "%[1]s: mode 0644 -> 0600\n", "0600"]`, b.work+"/a"),
		`file.content(h, path = W + "/a", data = "one\n2\n").diff`,
		`file.content(h, path = W + "/a", data = "one\n2\n", mode = "0600").diff`,
		`file.stat(h, path = W + "/a").out.mode`)
	// a new content keeps the mode
	b.want(`["0600", True, False]`,
		`[file.content(h, path = W + "/a", data = "3"), file.stat(h, path = W + "/a").out.mode][1]`,
		`file.content(h, path = W + "/a", data = "", if_sha256 = "4e07408562bedb8b60ce05c1decfe3ad16b72230967de01f640b7e4729b49fce").changed`,
		`file.content(h, path = W + "/a", data = "").changed`)
	if err := os.Symlink("a", filepath.Join(b.work, "l")); err != nil {
		t.Fatal(err)
	}
	b.want(`["precondition", "precondition", "concurrent_modification", "invalid_argument", "invalid_argument", "invalid_argument", "invalid_argument", "precondition"]`,
		`kind(file.content, h, path = W + "/l", data = "x")`,
		`kind(file.content, h, path = W, data = "x")`,
		`kind(file.content, h, path = W + "/a", data = "x", if_sha256 = "00")`,
		`kind(file.content, h, path = W + "/a")`,
		`kind(file.content, h, path = "a", data = "x")`,
		`kind(file.content, h, path = W + "/a", data = "x", mode = "rw")`,
		`kind(file.content, h, path = W + "/a", data = "x", owner = "-x")`,
		`kind(file.content, h, path = W + "/no/a", data = "x")`)
	b.has("a", "")
	b.write("big", strings.Repeat("x\n", 200<<10))
	b.want(fmt.Sprintf(`["%[1]s: 409600 bytes -> 2 bytes\n", "%[1]s: 2 bytes -> 1 bytes\n"]`, b.work+"/big"),
		`file.content(h, path = W + "/big", data = "y\n").diff`, `file.content(h, path = W + "/big", data = "\x00").diff`)
	if left, _ := filepath.Glob(b.work + "/.sr*"); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
}

func TestSecretContent(t *testing.T) {
	b := newBench(t)
	if err := os.WriteFile(filepath.Join(b.env.Root, "s"), []byte("hush"), 0o600); err != nil {
		t.Fatal(err)
	}
	b.twice(`file.content(h, path = "W/s", secret_data = secret("file:` + b.env.Root + `/s"), mode = "0600")`)
	b.has("s", "hush")
	// a template with a secret among its data is a secret (spec §4)
	conf := `template.render("user: {{.user}}\npassword: {{.pw}}\n", user = "app", pw = secret("file:` + b.env.Root + `/s"))`
	b.twice(`file.content(h, path = "W/conf", secret_data = ` + conf + `, mode = "0600")`)
	b.has("conf", "user: app\npassword: hush\n")
	b.want(`["secret", "string"]`, `type(`+conf+`)`, `type(template.render("{{.a}}", a = 1))`)
	for expr, want := range map[string]string{
		`template.render("{{.nope}}", pw = secret("env:X"))`: `map has no entry for key "nope"`,
		conf + ` + "x"`: "unknown binary op",
		`file.content(h, path = "W/x", data = ` + conf + `)`: "want string, got secret",
		`host("x", password = ` + conf + `)`:                 "want secret(...)",
	} {
		if _, err := b.course(sdktest.Shell{}, strings.ReplaceAll(expr, "W/", b.work+"/")); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", expr, err)
		}
	}
}

func TestFileCopyAndFetch(t *testing.T) {
	b := newBench(t)
	big := strings.Repeat("0123456789abcdef", 100<<10)
	if err := os.WriteFile(filepath.Join(b.env.Root, "src"), []byte(big), 0o600); err != nil {
		t.Fatal(err)
	}
	b.twice(`file.copy(h, src = "src", dest = "W/d", mode = "0640")`)
	b.has("d", big)
	b.twice(`file.copy(h, src = "src", dest = "W/d", mode = "0600")`)
	b.twice(`file.fetch(h, path = "W/d", dest = "got/d")`)
	b.twice(`file.fetch(h, path = "W/d")`)
	for _, f := range []string{b.env.Root + "/got/d", b.env.RunDir + "/fetch/target" + b.work + "/d"} {
		if got, err := os.ReadFile(f); err != nil || string(got) != big {
			t.Errorf("%s: %d bytes, %v", f, len(got), err)
		}
	}
	b.want(`["local_file", "precondition", "error", "invalid_argument", "héé", b"héé", 5]`,
		`kind(file.copy, h, src = "none", dest = W + "/d")`,
		`kind(file.copy, h, src = "src", dest = W)`,
		`kind(file.read, h, path = W + "/d")`,
		`kind(file.read, h, path = "d")`,
		`[file.content(h, path = W + "/r", data = "héé"), file.read(h, path = W + "/r").out.text][1]`,
		`file.read(h, path = W + "/r").out.data`, `file.read(h, path = W + "/r").out.size`)
	b.env.RunDir = ""
	b.want(`["invalid_argument"]`, `kind(file.fetch, h, path = W + "/d")`)
}

// sources makes files of the project, with their directories.
func (b *bench) sources(files map[string]string) {
	b.t.Helper()
	for name, data := range files {
		p := filepath.Join(b.env.Root, name)
		mode := fs.FileMode(0o600)
		if strings.HasPrefix(data, "#!") {
			mode = 0o700
		}
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o700), os.WriteFile(p, []byte(data), mode)); err != nil {
			b.t.Fatal(err)
		}
	}
}

// listing is what is below a directory: names, modes and contents.
func listing(t *testing.T, root string) string {
	t.Helper()
	var out strings.Builder
	if err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		fmt.Fprintf(&out, "%s %o", rel, info.Mode().Perm())
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			fmt.Fprintf(&out, " %s", data)
		}
		out.WriteString("; ")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(out.String())
}

// All is in the test's own directory. What delete refuses above that, and what
// root refuses, is for the containers of the lab.
func TestTree(t *testing.T) {
	b := newBench(t)
	b.sources(map[string]string{"www/index.html": "one", "www/a b/run": "#!/bin/sh", "www/a b/-c/deep": "x", "link/f": "x"})
	dest := filepath.Join(b.work, "d")
	b.want(`[True]`, `(lambda r: r.changed and r.out.files == ["a b/-c/deep", "a b/run", "index.html"] and r.out.removed == 0)(file.tree(h, src = "www", dest = W + "/d"))`)
	b.twice(`file.tree(h, src = "www", dest = "W/fresh", mode = "0640", dir_mode = "0750")`)
	if got, want := listing(t, dest), `. 755; a b 755; a b/-c 755; a b/-c/deep 644 x; a b/run 755 #!/bin/sh; index.html 644 one;`; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}

	// what is there keeps its mode; what is not of the project stays
	b.sources(map[string]string{"www/index.html": "two"})
	odd := "old/new\nline"
	if err := errors.Join(os.Chmod(filepath.Join(dest, "index.html"), 0o604), os.Mkdir(filepath.Join(dest, "old"), 0o700), os.WriteFile(filepath.Join(dest, odd), nil, 0o600),
		os.Symlink("/etc", filepath.Join(dest, "gone"))); err != nil {
		t.Fatal(err)
	}
	b.twice(`file.tree(h, src = "www", dest = "W/d")`)
	b.has("d/index.html", "two")
	if info, err := os.Stat(filepath.Join(dest, "index.html")); err != nil || info.Mode().Perm() != 0o604 {
		t.Errorf("%v, %v", info, err)
	}
	b.mode = "check"
	b.want(`[True, False]`,
		`(lambda d: all([x in d for x in ["to be removed: 3", "  old\n", "  gone\n", "  old/new\\nline\n", "another mode, owner or group: 6"]]))(file.tree(h, src = "www", dest = W + "/d", delete = True, mode = "0600", dir_mode = "0700").diff)`,
		`"index" in file.tree(h, src = "www", dest = W + "/d").diff`)
	b.mode = ""
	b.want(`[3]`, `file.tree(h, src = "www", dest = W + "/d", delete = True).out.removed`)
	b.twice(`file.tree(h, src = "www", dest = "W/d", delete = True, mode = "0600", dir_mode = "0700", owner = "` + strconv.Itoa(os.Getuid()) + `", group = "` + strconv.Itoa(os.Getgid()) + `")`)
	if got, want := listing(t, dest), `. 700; a b 700; a b/-c 700; a b/-c/deep 600 x; a b/run 600 #!/bin/sh; index.html 600 two;`; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}

	// an empty directory of the project does not empty one of the host
	if err := errors.Join(os.Mkdir(filepath.Join(b.env.Root, "empty"), 0o700), os.Symlink("/etc", filepath.Join(b.env.Root, "link", "l")), os.Symlink(dest, filepath.Join(b.work, "l")),
		os.MkdirAll(filepath.Join(b.work, "odd", "index.html"), 0o700), os.MkdirAll(filepath.Join(b.work, "led"), 0o700), os.Symlink("/etc", filepath.Join(b.work, "led", "a b"))); err != nil {
		t.Fatal(err)
	}
	b.write("file", "x")
	b.want(`["local_file", "local_file", "local_file", "local_file", "precondition", "precondition", "precondition", "precondition", "precondition", "invalid_argument", "invalid_argument"]`,
		`kind(file.tree, h, src = "empty", dest = W + "/d", delete = True)`,
		`kind(file.tree, h, src = "link", dest = W + "/d")`,
		`kind(file.tree, h, src = "missing", dest = W + "/d")`,
		`kind(file.tree, h, src = "www/index.html", dest = W + "/d")`,
		`kind(file.tree, h, src = "www", dest = W + "/l")`,
		`kind(file.tree, h, src = "www", dest = W + "/file")`,
		`kind(file.tree, h, src = "www", dest = W + "/odd")`,
		`kind(file.tree, h, src = "www", dest = W + "/led")`,
		`kind(file.tree, h, src = "www", dest = W + "/no/d")`,
		`kind(file.tree, h, src = "www", dest = "d")`,
		`kind(file.tree, h, src = "www", dest = W + "/d", dir_mode = "x")`)
	if left, err := filepath.Glob(filepath.Join(b.work, "*", ".sr*")); len(left) != 0 || err != nil {
		t.Errorf("left: %v, %v", left, err)
	}
}

// Many files, more than fit in the arguments of one command.
func TestTreeOfMany(t *testing.T) {
	b := newBench(t)
	files := map[string]string{}
	for i := range 3000 {
		files[fmt.Sprintf("many/%02d/%s%d", i%20, strings.Repeat("long-", 20), i)] = strconv.Itoa(i)
	}
	b.sources(files)
	b.twice(`file.tree(h, src = "many", dest = "W/d", delete = True)`)
	b.want(`[True]`, `"  and 3001 more" in file.tree(h, src = "many", dest = W + "/e").diff`)
}

// The keys of a file elsewhere than in a home, which only the lab changes.
func TestAuthorizedKeysElsewhere(t *testing.T) {
	b := newBench(t)
	const key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIKqLbvQkZuS1EDFrdUPm7ZWnfTAlkAyOwXAc6CI0eGWz"
	b.write("keys", "# mine\nssh-dss AAAA old")
	b.twice(`user.authorized_keys(h, user = "deploy", path = "W/keys", keys = ["` + key + ` ci"])`)
	b.has("keys", "# mine\nssh-dss AAAA old\n"+key+" ci\n")
	b.twice(`user.authorized_keys(h, user = "deploy", path = "W/keys", keys = ["no-pty ` + key + `"], exclusive = True)`)
	b.has("keys", "# mine\nno-pty "+key+"\n")
	b.twice(`user.authorized_keys(h, user = "deploy", path = "W/keys", keys = ["` + key + `"], state = "absent")`)
	b.has("keys", "# mine\n")
	b.twice(`user.authorized_keys(h, user = "deploy", path = "W/new", keys = ["` + key + `"])`)
	if info, err := os.Stat(filepath.Join(b.work, "new")); err != nil || info.Mode().Perm() != 0o644 {
		t.Errorf("%v, %v", info, err)
	}
	b.want(`["invalid_argument", "invalid_argument", "invalid_argument", "precondition", "precondition"]`,
		`kind(user.authorized_keys, h, user = "deploy", keys = [], exclusive = True)`,
		`kind(user.authorized_keys, h, user = "deploy", keys = ["`+key+`"], exclusive = True, state = "absent")`,
		`kind(user.authorized_keys, h, user = "-x", keys = ["`+key+`"])`,
		`kind(user.authorized_keys, h, user = "sidera-no-such-user", keys = ["`+key+`"])`,
		`kind(user.authorized_keys, h, user = "deploy", path = W, keys = ["`+key+`"])`)
	b.mode = "check"
	b.want(`[True]`, `"SHA256:" in user.authorized_keys(h, user = "sidera-no-such-user", keys = ["`+key+`"]).diff`)
}

// The tree is in the test's own directory, links included; what recurse
// refuses above that is for the containers of the lab (TestAttrsRace).
func TestFileTree(t *testing.T) {
	b := newBench(t)
	b.twice(`file.directory(h, path = "W/t/a/b", parents = True)`)
	b.twice(`file.directory(h, path = "W/elsewhere", mode = "0711")`)
	b.write("t/f", "x")
	b.write("t/a/b/new\nline", "x")
	b.write("elsewhere/out", "x")
	for name, target := range map[string]string{"t/link": "../elsewhere/out", "t/a/dirlink": "../../elsewhere"} {
		if err := os.Symlink(target, filepath.Join(b.work, name)); err != nil {
			t.Fatal(err)
		}
	}
	modes := func(want string) {
		t.Helper()
		got := map[string]int{}
		err := filepath.WalkDir(b.work, func(_ string, d fs.DirEntry, err error) error {
			if err != nil || d.Type()&fs.ModeSymlink != 0 {
				return err
			}
			fi, err := d.Info()
			if err == nil {
				got[fi.Mode().String()]++
			}
			return err
		})
		if text := fmt.Sprint(got); err != nil || !strings.Contains(text, want) || !strings.Contains(text, "drwx--x--x:1") {
			t.Errorf("modes %s, %v, want %s", text, err, want)
		}
	}
	b.twice(`file.attrs(h, path = "W/t", mode = "0640", dir_mode = "2750", recurse = True, owner = "` + strconv.Itoa(os.Getuid()) + `", group = "` + strconv.Itoa(os.Getgid()) + `")`)
	modes("dgrwxr-x---:3")
	modes("-rw-r-----:2")
	b.twice(`file.attrs(h, path = "W/t", dir_mode = "0700", recurse = True)`) // the setgid bit goes, too
	modes("-rw-r-----:2")
	b.twice(`file.attrs(h, path = "W/t/a", mode = "0400", recurse = True)`)
	modes("-r--------:1")
	b.twice(`file.attrs(h, path = "W/t/f", mode = "0600", recurse = True)`)
	b.want(`["invalid_argument", "invalid_argument", "precondition", "error"]`,
		`kind(file.attrs, h, path = W + "/t", dir_mode = "0700")`,
		`kind(file.attrs, h, path = W + "/t", dir_mode = "x", recurse = True)`,
		`kind(file.attrs, h, path = W + "/t/link", mode = "0644", recurse = True)`,
		`kind(file.attrs, h, path = W + "/t", owner = "no-such-user", recurse = True)`)
	for i := range 25 {
		b.write(fmt.Sprintf("t/many%02d", i), "x")
	}
	b.mode = "check"
	b.want(`[True]`, `"/t: paths that differ from mode 0640, owner no-such-user: 30" in file.attrs(h, path = W + "/t", mode = "0640", owner = "no-such-user", recurse = True).diff`)
	b.mode = ""
	b.want(`[True, True, ""]`,
		`"new\\nline" in file.attrs(h, path = W + "/t/a", mode = "0644", recurse = True).diff`,
		`"  and 6 more" in file.attrs(h, path = W + "/t", mode = "0644", recurse = True).diff`,
		`file.attrs(h, path = W + "/t", mode = "0644", recurse = True).diff`)
}

func TestFilePaths(t *testing.T) {
	b := newBench(t)
	b.twice(`file.directory(h, path = "W/d/e/f", parents = True, mode = "0700")`)
	b.twice(`file.directory(h, path = "W/d", mode = "0750")`)
	b.twice(`file.attrs(h, path = "W/d", mode = "2700")`)
	b.twice(`file.attrs(h, path = "W/d", mode = "0700")`)
	b.twice(`file.link(h, path = "W/l", target = "d")`)
	b.twice(`file.link(h, path = "W/l", target = "d/e")`)
	b.write("f", "x")
	b.twice(`file.link(h, path = "W/f", target = "d", force = True)`)
	b.write("f2", "x")
	b.want(`["precondition", "precondition", "precondition", "precondition", "precondition", "invalid_argument", "error", "invalid_argument"]`,
		`kind(file.directory, h, path = W + "/x/y")`,
		`kind(file.directory, h, path = W + "/f2")`,
		`kind(file.attrs, h, path = W + "/l", mode = "0600")`,
		`kind(file.link, h, path = W + "/f2", target = "d")`,
		`kind(file.link, h, path = W + "/d", target = "d", force = True)`,
		`kind(file.link, h, path = W + "/l", target = "")`,
		`kind(file.absent, h, path = W + "/d")`,
		`kind(file.absent, h, path = "/", recurse = True)`)
	b.want(`[("link", "d/e"), (True, "file", 1, "2d711642b726b04401627ca9fbac32f5c8530fb1903cc4db02258717921a4881"), (False, "absent"), True]`,
		`(lambda s: (s.type, s.target))(file.stat(h, path = W + "/l").out)`,
		`(lambda s: (s.exists, s.type, s.size, s.sha256))(file.stat(h, path = W + "/f2", checksum = True).out)`,
		`(lambda s: (s.exists, s.type))(file.stat(h, path = W + "/none").out)`,
		`file.stat(h, path = W + "/f2").out.mtime.startswith("20")`)
	b.twice(`file.absent(h, path = "W/l")`)
	b.twice(`file.absent(h, path = "W/f2")`)
	b.twice(`file.absent(h, path = "W/d", recurse = True)`)
}

func TestFind(t *testing.T) {
	b := newBench(t)
	b.write("b.log", "12345")
	b.write("a b.log", "1")
	b.write("c.txt", "")
	if err := os.Mkdir(b.work+"/d", 0o700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-73 * time.Hour)
	if err := os.Chtimes(b.work+"/b.log", old, old); err != nil {
		t.Fatal(err)
	}
	names := func(args string) string {
		return `[p[len(W) + 1:] for p in file.find(h, root = W` + args + `).out.paths]`
	}
	b.want(`[["a b.log", "b.log", "c.txt"], ["a b.log", "b.log"], ["", "d"], ["b.log"], ["b.log"], [], ["b.log"], []]`,
		names(""), names(`, glob = "*.log"`), names(`, type = "directory"`), names(`, older_than_days = 2`), names(`, older_than_days = 3`),
		names(`, older_than_days = 4`), names(`, min_size = 5`), names(`, min_size = 6`))
	b.want(`["precondition", "invalid_argument", "invalid_argument"]`, `kind(file.find, h, root = W + "/c.txt")`, `kind(file.find, h, root = "x")`, `kind(file.find, h, root = W, min_size = -1)`)
}

func TestTempdir(t *testing.T) {
	b := newBench(t)
	dirs := strings.Split(b.eval(`file.tempdir(h).out.path`, `file.tempdir(h, keep = True).out.path`), `"`)
	if _, err := os.Stat(dirs[1]); !strings.HasPrefix(dirs[1], "/tmp/") || !os.IsNotExist(err) {
		t.Errorf("%s: %v", dirs[1], err)
	}
	if fi, err := os.Stat(dirs[3]); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("%s: %v", dirs[3], err)
	}
	_ = os.Remove(dirs[3])
}

// cut loses the first answer of file_tempdir, after the host did its work, as
// a run does that is cut short there.
type cut struct {
	sdktest.Shell
	dirs []string
}

func (c *cut) Exec(ctx context.Context, h *fleet.Host, become string, q *pluginv1.ExecRequest) (*pluginv1.ExecResponse, error) {
	r, err := c.Shell.Exec(ctx, h, become, q)
	if q.GetName() == "file_tempdir" {
		c.dirs = append(c.dirs, q.GetArgs()[0])
		if len(c.dirs) == 1 && err == nil {
			err = errors.New("the answer is lost")
		}
	}
	return r, err
}

func TestTempdirCutShort(t *testing.T) {
	b := newBench(t)
	b.secret = []byte("a secret of a run")
	c := &cut{}
	if _, err := b.course(c, `file.tempdir(h, keep = True)`); err == nil {
		t.Fatal("the answer is not lost")
	}
	dir := c.dirs[0]
	t.Cleanup(func() { _ = os.Remove(dir) })
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("%s: %v", dir, err)
	}
	// repeated, it finds its directory, and removes it at the end
	if got, err := b.course(c, `file.tempdir(h).out.path`); err != nil || got != `["`+dir+`"]` {
		t.Errorf("got %s, %v, want %s", got, err, dir)
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Errorf("%s is left: %v", dir, err)
	}
	// a run that goes on, or ends there, leaves nothing either
	c.dirs = nil
	if got, err := b.course(c, `kind(file.tempdir, h)`); err != nil || got == `[None]` {
		t.Errorf("%s, %v", got, err)
	}
	if _, err := os.Lstat(dir); len(c.dirs) != 1 || c.dirs[0] != dir || !os.IsNotExist(err) {
		t.Errorf("%q is left: %v", c.dirs, err)
	}
	// what is not a directory of its own is not used
	for name, plant := range map[string]func() error{
		"link": func() error { return os.Symlink(b.work, dir) },
		"file": func() error { return os.WriteFile(dir, nil, 0o600) },
	} {
		if err := plant(); err != nil {
			t.Fatal(err)
		}
		if got, err := b.course(sdktest.Shell{}, `kind(file.tempdir, h, keep = True)`); err != nil || got != `["error"]` {
			t.Errorf("%s: %s, %v", name, got, err)
		}
		if err := os.Remove(dir); err != nil {
			t.Fatal(err)
		}
	}
}

func TestUnpack(t *testing.T) {
	b := newBench(t)
	var tarball bytes.Buffer
	gz := gzip.NewWriter(&tarball)
	w := tar.NewWriter(gz)
	_ = w.WriteHeader(&tar.Header{Name: "app-1.0/bin/app", Mode: 0o755, Size: 2})
	_, _ = io.WriteString(w, "hi")
	_, _ = w.Close(), gz.Close()
	var zipped bytes.Buffer
	z := zip.NewWriter(&zipped)
	f, _ := z.Create("z/app")
	_, _ = io.WriteString(f, "zip")
	_ = z.Close()
	for name, data := range map[string][]byte{"a.tar.gz": tarball.Bytes(), "a.zip": zipped.Bytes(), "bad.tgz": []byte("no"), "a.rar": nil} {
		if err := os.WriteFile(filepath.Join(b.env.Root, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	b.twice(`file.unpack(h, src = "a.tar.gz", dest = "W/opt", creates = "W/opt/bin/app", strip = 1)`)
	b.has("opt/bin/app", "hi")
	if err := os.WriteFile(filepath.Join(b.work, "dl.tar.gz"), tarball.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	b.twice(`file.unpack(h, host_src = "W/dl.tar.gz", dest = "W/hs", creates = "W/hs/bin/app", strip = 1)`)
	b.has("hs/bin/app", "hi")
	if _, err := os.Stat(filepath.Join(b.work, "dl.tar.gz")); err != nil {
		t.Errorf("host archive not kept: %v", err)
	}
	b.want(`["invalid_argument", "invalid_argument", "invalid_argument"]`,
		`kind(file.unpack, h, src = "a.tar.gz", host_src = W + "/dl.tar.gz", dest = W + "/hs", creates = W + "/hs/x")`,
		`kind(file.unpack, h, dest = W + "/hs", creates = W + "/hs/x")`,
		`kind(file.unpack, h, host_src = "dl.tar.gz", dest = W + "/hs", creates = W + "/hs/x")`)
	if _, err := exec.LookPath("unzip"); err == nil {
		b.twice(`file.unpack(h, src = "a.zip", dest = "W/z", creates = "W/z/z/app")`)
		b.has("z/z/app", "zip")
	}
	b.want(`["error", "precondition", "invalid_argument", "invalid_argument", "invalid_argument", "local_file"]`,
		`kind(file.unpack, h, src = "bad.tgz", dest = W + "/opt", creates = W + "/opt/x")`,
		`kind(file.unpack, h, src = "a.tar.gz", dest = W + "/opt", creates = W + "/opt/x")`,
		`kind(file.unpack, h, src = "a.rar", dest = W + "/opt", creates = W + "/opt/x")`,
		`kind(file.unpack, h, src = "a.zip", dest = W + "/opt", creates = W + "/opt/x", strip = 1)`,
		`kind(file.unpack, h, src = "a.zip", dest = "-x", creates = W + "/opt/x")`,
		`kind(file.unpack, h, src = "none.tar", dest = W + "/opt", creates = W + "/opt/x")`)
	if left, _ := filepath.Glob(b.work + "/opt/.sr*"); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
}

// plantTarLink creates a symlink at <archive>.tar -> victim right before
// file_unpack runs, simulating a local user racing the decompression step.
type plantTarLink struct {
	sdktest.Shell
	victim string
}

func (p plantTarLink) Exec(ctx context.Context, h *fleet.Host, user string, q *pluginv1.ExecRequest) (*pluginv1.ExecResponse, error) {
	if q.GetName() == "file_unpack" && len(q.GetArgs()) > 0 {
		dir := filepath.Dir(q.GetArgs()[0])
		if fi, err := os.Stat(dir); err != nil || filepath.Dir(dir) != "/tmp" || fi.Mode().Perm() != 0o700 {
			return nil, fmt.Errorf("expected private staging directory, got %s", dir)
		}
		if err := os.Symlink(p.victim, q.GetArgs()[0]+".tar"); err != nil {
			return nil, err
		}
	}
	return p.Shell.Exec(ctx, h, user, q)
}

func TestUnpackIgnoresArchiveTarSymlink(t *testing.T) {
	b := newBench(t)
	var tarball bytes.Buffer
	gz := gzip.NewWriter(&tarball)
	w := tar.NewWriter(gz)
	_ = w.WriteHeader(&tar.Header{Name: "app/ok", Mode: 0o644, Size: 2})
	_, _ = io.WriteString(w, "hi")
	_, _ = w.Close(), gz.Close()
	if err := os.WriteFile(filepath.Join(b.env.Root, "a.tar.gz"), tarball.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	b.write("victim", "keep")
	if _, err := b.course(plantTarLink{victim: b.work + "/victim"}, fmt.Sprintf(`file.unpack(h, src = "a.tar.gz", dest = %q, creates = %q)`, b.work+"/out", b.work+"/out/app/ok")); err != nil {
		t.Fatal(err)
	}
	b.has("victim", "keep")
	b.has("out/app/ok", "hi")
}

func TestEdit(t *testing.T) {
	b := newBench(t)
	b.write("c", "Port 22\n#PermitRootLogin yes\nEnd")
	b.twice(`file.line(h, path = "W/c", line = "PermitRootLogin no", match = "^#?PermitRootLogin ")`)
	b.twice(`file.block(h, path = "W/c", block = "Match all\n  X yes", after = "^Port")`)
	b.twice(`file.replace(h, path = "W/c", regex = "^Port (\\d\\d)$", repl = "Port 2$1")`)
	b.has("c", "Port 222\n# BEGIN managed by sidera\nMatch all\n  X yes\n# END managed by sidera\nPermitRootLogin no\nEnd\n")
	b.twice(`file.line(h, path = "W/new", line = "x", create = True, mode = "0600")`)
	b.has("new", "x\n")
	b.want(`["precondition", False, "invalid_argument", False]`,
		`kind(file.line, h, path = W + "/none", line = "x")`,
		`file.line(h, path = W + "/none", line = "x", state = "absent", create = True).changed`,
		`kind(file.replace, h, path = W + "/c", regex = "End", repl = "End End")`,
		`file.stat(h, path = W + "/none").out.exists`)
}

// Scripts from a Windows checkout run; every other file keeps its bytes.
func TestCRLF(t *testing.T) {
	b := newBench(t)
	for name, text := range map[string]string{
		"look.sh": "if true; then\r\n\tprintf 'a\rb'\r\nfi\r\ncase x in\r\nx) echo c ;;\r\nesac",
		"made.sh": "check() { test -e \"$1\"; }\r\napply() { touch \"$1\"; }\r\n",
	} {
		if err := os.WriteFile(filepath.Join(b.env.Root, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	b.twice(`cmd.ensure(h, src = "made.sh", args = ["W/a"])`)
	b.want(`["a\rbc\n", "a\rbc\n", True, True]`,
		`cmd.query(h, src = "look.sh").out.stdout`,
		`cmd.sh(h, src = "look.sh").out.stdout`,
		`"\r\n" in local.read(src = "look.sh").out.content`,
		`file.copy(h, src = "made.sh", dest = W + "/b").out.sha256 == file.stat(h, path = W + "/b", checksum = True).out.sha256 and "\r\n" in file.read(h, path = W + "/b").out.text`)
}

// A program judges a new file before it takes the place of the old one.
func TestValidate(t *testing.T) {
	b := newBench(t)
	if err := os.WriteFile(filepath.Join(b.env.Root, "job.sh"), []byte("good copy\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const good = `, validate = ["grep", "-q", "good", "{}"])`
	b.twice(`file.content(h, path = "W/a", data = "good 1\n"` + good)
	b.twice(`file.copy(h, dest = "W/b", src = "job.sh"` + good)
	b.twice(`file.line(h, path = "W/a", line = "good 2", match = "^good"` + good)
	b.twice(`file.block(h, path = "W/a", block = "good 3"` + good)
	b.twice(`file.replace(h, path = "W/a", regex = "good 3", repl = "good 4"` + good)

	b.write("c", "good\n")
	refused := func(call string) string {
		return `(lambda e: (e.kind, e.message.replace(W, "W")))(attempt(` + call + `).error)`
	}
	b.want(`[("invalid_content", "W/c stays as it was: sh refuses the new content, with status 3: bad line"), `+
		`("invalid_content", "W/c stays as it was: sh refuses the new content, with status 3: what it says is left out, as the content is secret"), `+
		`("missing_tool", "none of these tools is installed: sr-none"), `+
		`("invalid_content", "W/c stays as it was: sh changed the new file"), "invalid_content", "invalid_content", "invalid_content", "invalid_content"]`,
		refused(`file.content, h, path = W + "/c", data = "bad line", validate = ["sh", "-c", "cat \"$1\"; exit 3", "x", "{}"]`),
		refused(`file.content, h, path = W + "/c", secret_data = secret("file:`+b.env.Root+`/job.sh"), validate = ["sh", "-c", "cat \"$1\"; exit 3", "x", "{}"]`),
		refused(`file.content, h, path = W + "/c", data = "x", validate = ["sr-none", "{}"]`),
		refused(`file.content, h, path = W + "/c", data = "x", validate = ["sh", "-c", "echo y >>\"$1\"", "x", "{}"]`),
		`kind(file.copy, h, dest = W + "/c", src = "job.sh", validate = ["false", "{}"])`,
		`kind(file.line, h, path = W + "/c", line = "x", validate = ["false", "{}"])`,
		`kind(file.block, h, path = W + "/c", block = "x", validate = ["false", "{}"])`,
		`kind(file.replace, h, path = W + "/c", regex = "good", repl = "x", validate = ["false", "{}"])`)
	b.has("c", "good\n")
	if left, err := filepath.Glob(b.work + "/.sr.*"); err != nil || len(left) > 0 {
		t.Errorf("left behind: %v, %v", left, err)
	}

	// one {}, not in the program; nothing runs when the content stays
	b.want(`["invalid_argument", "invalid_argument", "invalid_argument", "invalid_argument", False]`,
		`kind(file.content, h, path = W + "/c", data = "x", validate = ["true"])`,
		`kind(file.content, h, path = W + "/c", data = "x", validate = ["cmp", "{}", "{}"])`,
		`kind(file.content, h, path = W + "/c", data = "x", validate = ["{}"])`,
		`kind(file.copy, h, dest = W + "/c", src = "job.sh", validate = ["true"])`,
		`file.content(h, path = W + "/c", data = "good\n", validate = ["false", "{}"]).changed`)
	// a name of the new file inside an argument, with spaces and patterns next to it
	b.want(`[True]`, `file.content(h, path = W + "/c", data = "good\n\n", validate = ["sh", "-c", "test \"$1\" = \"a * b\" && test -f \"${2#--file=}\"", "x", "a * b", "--file={}"]).changed`)
}

// racing changes a file after the operation has read it.
type racing struct {
	sdktest.Shell
	file string
}

func (r racing) Exec(ctx context.Context, h *fleet.Host, user string, q *pluginv1.ExecRequest) (*pluginv1.ExecResponse, error) {
	if q.GetName() == "file_write" {
		if err := os.WriteFile(r.file, []byte("theirs"), 0o600); err != nil {
			return nil, err
		}
	}
	return r.Shell.Exec(ctx, h, user, q)
}

// swapToSymlink replaces path with a symlink to target right before file_set
// runs, simulating a local user racing between file_stat and file_set.
type swapToSymlink struct {
	sdktest.Shell
	path, target string
	afterRm      bool // the link comes after the script removed the path
}

func (s swapToSymlink) Exec(ctx context.Context, h *fleet.Host, user string, q *pluginv1.ExecRequest) (*pluginv1.ExecResponse, error) {
	if q.GetName() == "file_set" {
		_ = os.RemoveAll(s.path)
		if err := os.Symlink(s.target, s.path); err != nil {
			return nil, err
		}
		if s.afterRm {
			q.Script = "rm() { :; }\n" + q.Script
		}
	}
	return s.Shell.Exec(ctx, h, user, q)
}

func TestFileSetRefusesSymlinkRace(t *testing.T) {
	b := newBench(t)
	victim := b.work + "/victim"
	b.write("victim", "secret")
	if err := os.Chmod(victim, 0o600); err != nil {
		t.Fatal(err)
	}
	b.write("managed", "hello")
	if _, err := b.course(swapToSymlink{path: b.work + "/managed", target: victim}, fmt.Sprintf(`file.attrs(h, path = %q, mode = "0644")`, b.work+"/managed")); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("file.attrs on raced symlink: %v", err)
	}
	if fi, err := os.Stat(victim); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("victim mode changed: %v, %v", fi, err)
	}
	victimDir := b.work + "/vdir"
	if err := os.Mkdir(victimDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := b.course(swapToSymlink{path: b.work + "/newdir", target: victimDir}, fmt.Sprintf(`file.directory(h, path = %q, mode = "0755")`, b.work+"/newdir")); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("file.directory on raced symlink: %v", err)
	}
	if fi, err := os.Stat(victimDir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("victimDir mode changed: %v, %v", fi, err)
	}
	if _, err := b.course(swapToSymlink{path: b.work + "/l", target: victimDir, afterRm: true}, fmt.Sprintf(`file.link(h, path = %q, target = "/x/planted")`, b.work+"/l")); err == nil || !strings.Contains(err.Error(), "cannot make the link") {
		t.Errorf("file.link on raced symlink: %v", err)
	}
	if left, err := os.ReadDir(victimDir); err != nil || len(left) != 0 {
		t.Errorf("file.link wrote in victimDir: %v, %v", left, err)
	}
}

func TestConcurrentModification(t *testing.T) {
	b := newBench(t)
	for _, call := range []string{
		`file.line(h, path = %q, line = "x")`, `file.block(h, path = %q, block = "x")`,
		`file.replace(h, path = %q, regex = "ours", repl = "x")`, `file.content(h, path = %q, data = "x")`,
	} {
		b.write("f", "ours")
		v, err := b.course(racing{file: b.work + "/f"}, fmt.Sprintf(call, b.work+"/f"))
		if err == nil || !strings.Contains(err.Error(), "changed by someone else") {
			t.Errorf("%s: %v, %v", call, v, err)
		}
		b.has("f", "theirs")
	}
}

func TestDownloadAndHTTP(t *testing.T) {
	b := newBench(t)
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "leaked:%s", r.Header.Get("X-Token"))
	}))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/file":
			_, _ = io.WriteString(w, "data")
		case "/echo":
			body, _ := io.ReadAll(r.Body)
			w.Header().Set("X-Seen", r.Header.Get("X-A")+r.Header.Get("X-Token"))
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, "%s %s", r.Method, body)
		case "/away":
			http.Redirect(w, r, other.URL, http.StatusFound)
		case "/big":
			_, _ = w.Write(make([]byte, 5<<20))
		default:
			http.Error(w, "gone away", http.StatusGone)
		}
	}))
	defer srv.Close()
	if err := os.WriteFile(filepath.Join(b.env.Root, "tok"), []byte("T"), 0o600); err != nil {
		t.Fatal(err)
	}
	token := `{"X-Token": secret("file:` + b.env.Root + `/tok")}`
	sum := sha256.Sum256([]byte("data"))
	hexsum := hex.EncodeToString(sum[:])
	b.twice(`file.download(h, url = "` + srv.URL + `/file", dest = "W/f", sha256 = "` + hexsum + `")`)
	b.has("f", "data")
	b.twice(`file.download(h, url = "` + srv.URL + `/file", dest = "W/f", sha256 = "` + hexsum + `", mode = "0600")`)
	b.twice(`file.download(h, url = "` + srv.URL + `/file", dest = "W/any", insecure = True)`)
	if _, err := exec.LookPath("curl"); err == nil {
		b.twice(`file.download(h, url = "` + srv.URL + `/file", dest = "W/t", sha256 = "` + hexsum + `", via = "target")`)
		b.has("t", "data")
		b.want(`["checksum", "download"]`,
			`kind(file.download, h, url = "`+srv.URL+`/file", dest = W + "/x", sha256 = "`+strings.Repeat("0", 64)+`", via = "target")`,
			`kind(file.download, h, url = "`+srv.URL+`/gone", dest = W + "/x", insecure = True, via = "target")`)
	}
	b.want(`["checksum", "http_status", "invalid_argument", "invalid_argument", "invalid_argument", "invalid_argument", "invalid_argument", False]`,
		`kind(file.download, h, url = "`+srv.URL+`/file", dest = W + "/x", sha256 = "`+strings.Repeat("0", 64)+`")`,
		`kind(file.download, h, url = "`+srv.URL+`/gone", dest = W + "/x", insecure = True)`,
		`kind(file.download, h, url = "`+srv.URL+`/file", dest = W + "/x")`,
		`kind(file.download, h, url = "`+srv.URL+`/file", dest = W + "/x", sha256 = "abc")`,
		`kind(file.download, h, url = "file:///etc/passwd", dest = W + "/x", insecure = True)`,
		`kind(file.download, h, url = "file:///etc/passwd", dest = W + "/x", insecure = True, via = "target")`,
		`kind(file.download, h, url = "`+srv.URL+`/file", dest = W + "/x", insecure = True, via = "target", secret_headers = `+token+`)`,
		`file.stat(h, path = W + "/x").out.exists`)

	b.want(`[(False, 200, "data"), (True, 201, "PUT b", "1T"), "leaked:", (410, "gone away\n")]`,
		`(lambda r: (r.changed, r.out.status, r.out.body))(http.get(url = "`+srv.URL+`/file"))`,
		`(lambda r: (r.changed, r.out.status, r.out.body, r.out.headers["x-seen"]))(http.request(url = "`+srv.URL+`/echo", method = "PUT", body = "b", headers = {"X-A": "1"}, secret_headers = `+token+`))`,
		`http.get(url = "`+srv.URL+`/away", secret_headers = `+token+`).out.body`,
		`(lambda r: (r.out.status, r.out.body))(http.get(url = "`+srv.URL+`/gone", ok_codes = [410]))`)
	b.want(`[("http_status", True), "too_large", "http", "invalid_argument"]`,
		`(lambda e: (e.kind, e.message.endswith("410 Gone: gone away")))(attempt(http.get, url = "`+srv.URL+`/gone").error)`,
		`kind(http.get, url = "`+srv.URL+`/big")`, `kind(http.get, url = "http://127.0.0.1:1/")`, `kind(http.get, url = "ftp://x/")`)

	// a server of a private CA: trusted with ca only
	tlsSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "private") }))
	// nothing but the post-quantum exchange: the client must have it
	tlsSrv.TLS = &tls.Config{MinVersion: tls.VersionTLS13, CurvePreferences: []tls.CurveID{tls.X25519MLKEM768}}
	tlsSrv.StartTLS()
	defer tlsSrv.Close()
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tlsSrv.Certificate().Raw})
	for name, data := range map[string][]byte{"ca.pem": ca, "none.pem": []byte("no")} {
		if err := os.WriteFile(filepath.Join(b.env.Root, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// basic authentication, dropped on a redirect to another host
	auth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/away" {
			http.Redirect(w, r, other.URL, http.StatusFound)
			return
		}
		u, pw, _ := r.BasicAuth()
		_, _ = fmt.Fprintf(w, "%s:%s", u, pw)
	}))
	defer auth.Close()
	b.want(`["app:T", "app:T", "leaked:", "invalid_argument", "invalid_argument"]`,
		`http.get(url = "`+auth.URL+`", user = "app", password = secret("file:`+b.env.Root+`/tok")).out.body`,
		`http.request(url = "`+auth.URL+`", method = "GET", user = "app", password = secret("file:`+b.env.Root+`/tok")).out.body`,
		`http.get(url = "`+auth.URL+`/away", user = "app", password = secret("file:`+b.env.Root+`/tok")).out.body`,
		`kind(http.get, url = "`+auth.URL+`", user = "app")`,
		`kind(http.get, url = "`+auth.URL+`", password = secret("file:`+b.env.Root+`/tok"))`)
	b.want(`[(201, "POST {\"pw\": \"T\"}"), "invalid_argument"]`,
		`(lambda r: (r.out.status, r.out.body))(http.request(url = "`+srv.URL+`/echo", secret_body = template.render("{\"pw\": \"{{.pw}}\"}", pw = secret("file:`+b.env.Root+`/tok"))))`,
		`kind(http.request, url = "`+srv.URL+`/echo", body = "x", secret_body = secret("file:`+b.env.Root+`/tok"))`)

	b.want(`["private", (True, "private"), "http", "invalid_argument", "local_file"]`,
		`http.get(url = "`+tlsSrv.URL+`", ca = "ca.pem").out.body`,
		`(lambda r: (r.changed, r.out.body))(http.request(url = "`+tlsSrv.URL+`", method = "GET", ca = "ca.pem"))`,
		`kind(http.get, url = "`+tlsSrv.URL+`")`,
		`kind(http.get, url = "`+tlsSrv.URL+`", ca = "none.pem")`,
		`kind(http.get, url = "`+tlsSrv.URL+`", ca = "nope.pem")`)
	// the same CA as text, as a module from Git passes it
	b.want(`["private", "private", "invalid_argument", "invalid_argument"]`,
		`http.get(url = "`+tlsSrv.URL+`", ca_pem = local.read(src = "ca.pem").out.content).out.body`,
		`http.request(url = "`+tlsSrv.URL+`", method = "GET", ca_pem = local.read(src = "ca.pem").out.content).out.body`,
		`kind(http.get, url = "`+tlsSrv.URL+`", ca_pem = "no")`,
		`kind(http.get, url = "`+tlsSrv.URL+`", ca = "ca.pem", ca_pem = local.read(src = "ca.pem").out.content)`)
}

// requests keeps the events of the requests that were sent.
type requests []event.Event

func (r *requests) Write(e event.Event) error {
	if e.Type == event.Request {
		*r = append(*r, e)
	}
	return nil
}

func (r *requests) Close() error { return nil }

// The page of a run shows a request and its answer, but no body of one whose
// body is a secret: neither the one sent nor the answer.
func TestRequestEvents(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"given": "back"}`)
	}))
	defer srv.Close()
	b := newBench(t)
	if err := os.WriteFile(filepath.Join(b.env.Root, "tok"), []byte("harmless"), 0o600); err != nil {
		t.Fatal(err)
	}
	var seen requests
	b.bus = event.NewBus("", nil, nil, &seen)
	b.eval(`http.request(url = "`+srv.URL+`/open", body = "{\"name\": \"x\"}", headers = {"Content-Type": "application/json"}).out.status`,
		`http.request(url = "`+srv.URL+`/shut", secret_body = secret("file:`+b.env.Root+`/tok")).out.status`)
	if len(seen) != 2 {
		t.Fatalf("%d requests were told, not 2: %v", len(seen), seen)
	}
	open, shut := fmt.Sprint(seen[0].Attrs), fmt.Sprint(seen[1].Attrs)
	for _, want := range []string{"/open", "name", "given"} {
		if !strings.Contains(open, want) {
			t.Errorf("no %q in %s", want, open)
		}
	}
	if !strings.Contains(shut, "/shut") || strings.Contains(shut, "harmless") || strings.Contains(shut, "given") {
		t.Errorf("%s", shut)
	}
}

// What changes a system runs in the lab; here, what is refused before.
func TestRefused(t *testing.T) {
	b := newBench(t)
	for _, call := range []string{
		`user.user, h, name = "a b"`, `user.user, h, name = "-x"`, `user.user, h, name = "x", uid = -1`, `user.user, h, name = "x", group = "a:b"`,
		`user.user, h, name = "x", groups = ["ok", ""]`, `user.user, h, name = "x", comment = "a:b"`, `user.group, h, name = ""`,
		`pkg.package, h, name = "--root=/"`, `pkg.package, h, name = "x", version = "1 2"`, `pkg.package, h, name = "x", version = "1", state = "latest"`,
		`pkg.package, h`, `pkg.package, h, name = "x", names = ["y"]`, `pkg.package, h, names = ["x", "y"], version = "1"`, `pkg.package, h, names = ["x", "-y"]`,
		`service.service, h, name = "x", masked = True, state = "started"`, `service.service, h, name = "x", masked = True, enabled = True`,
		`service.service, h, name = "../x"`, `service.restart, h, name = "a b"`, `system.hostname, h, name = "a_b"`,
		`facts.gather, h, subsets = ["all"]`, `facts.getent, h, db = "passwd", key = "-s"`,
	} {
		b.want(`["invalid_argument"]`, `kind(`+call+`)`)
	}
}

// The names package managers give, flavours and branches of OpenBSD included.
func TestPackageNames(t *testing.T) {
	b := newBench(t)
	for _, name := range []string{"g++", "libstdc++6:i386", "python3.12", "openldap-server--", "jdk%21", "p5-DBI--%5"} {
		c := &canned{args: map[string][]string{}, stdin: map[string]string{}, answers: map[string][]string{"package": {"versions=x|1 manager=pkg_add"}}}
		if _, err := b.course(c, `pkg.package(h, name = "`+name+`").out.version`); err != nil || c.args["package"][4] != name {
			t.Errorf("%q: %v, %v", name, c.args["package"], err)
		}
	}
	for _, name := range []string{"", "-y", "%21", "a b", "a;b", "a/b", "$x"} {
		b.want(`["invalid_argument"]`, `kind(pkg.package, h, name = "`+name+`")`)
	}
}

// What an operation lacks is found before it changes anything.
func TestPreflight(t *testing.T) {
	b := newBench(t)
	if os.Getuid() == 0 {
		t.Skip("root lacks nothing")
	}
	said := func(call string) string {
		return `(lambda e: (e.kind, "_become = True" in e.message))(attempt(` + call + `).error)`
	}
	for _, call := range []string{
		`user.user, h, name = "sr-nobody"`, `user.group, h, name = "sr-nobody"`, `user.user, h, name = "root", shell = "/bin/none"`,
		`system.hostname, h, name = "sr-nobody"`, `file.content, h, path = "/etc/sr-nobody", data = "x"`,
		`file.directory, h, path = "/etc/sr-nobody"`, `file.link, h, path = "/etc/sr-nobody", target = "x"`,
		`file.absent, h, path = "/etc/passwd"`, `file.copy, h, src = "main.star", dest = "/etc/sr-nobody"`,
		`file.download, h, url = "http://127.0.0.1:1/", insecure = True, dest = "/etc/sr-nobody"`, `file.read, h, path = "/etc/shadow"`,
	} {
		want := `[("permission", True)]`
		if strings.HasPrefix(call, "file.read") {
			want = `[("error", False)]`
		}
		b.want(want, said(call))
	}
	b.want(`["precondition"]`, `kind(service.restart, h, name = "sr-nobody")`)
	c := &canned{args: map[string][]string{}, stdin: map[string]string{}, answers: map[string][]string{"file_stat": {"type=absent"}}}
	got, err := b.course(noTools{c}, `(lambda e: (e.kind, e.message))(attempt(file.unpack, h, src = "a.tar.xz", dest = "/x", creates = "/x/y").error)`)
	if err != nil || got != `[("missing_tool", "unpacking a.tar.xz needs tar, which is not installed")]` {
		t.Errorf("%s, %v", got, err)
	}
}

// noTools is a host with nothing installed.
type noTools struct{ *canned }

func (noTools) Features(context.Context, *fleet.Host, []string) (map[string]string, error) {
	return map[string]string{}, nil
}

func TestFacts(t *testing.T) {
	b := newBench(t)
	b.want(`[True, True, True, (True, "root"), False, False, "0", None]`,
		`facts.gather(h, subsets = ["os"]).out.os.kernel != ""`,
		`facts.gather(h, subsets = ["hardware"]).out.hardware.memory_mb > 0`,
		`"/" in [m.path for m in facts.gather(h, subsets = ["mounts", "net"]).out.mounts]`,
		`(lambda r: (r.found, r.fields[0]))(facts.getent(h, db = "passwd", key = "root").out)`,
		`facts.getent(h, db = "passwd", key = "no-such-user").out.found`,
		`facts.gather(h, subsets = ["os"]).changed`,
		`facts.getent(h, db = "group", key = "root").out.fields[2]`,
		`facts.gather(h, subsets = ["hardware"]).out.os`)
	b.want(`[True]`, `conn.ping(h).out.user != ""`)
	b.want(`[(True, ["no-such-tool"], False), "invalid_argument", "undeclared"]`,
		`(lambda r: (r.out.paths["sh"] != "", r.out.missing, r.changed))(facts.tools(h, names = ["sh", "no-such-tool"]))`,
		`kind(facts.tools, h, names = [])`,
		`kind(facts.tools, h, names = ["curl"])`)
}

func TestToolsOut(t *testing.T) {
	out, err := std.ToolsOut([]string{"b", "a", "c"}, map[string]string{"a": "/bin/a"})
	if err != nil || out.Paths["a"] != "/bin/a" || strings.Join(out.Missing, " ") != "b c" {
		t.Fatalf("%+v, %v", out, err)
	}
	for _, bad := range []map[string]string{{"a": "/bin/a\nb"}, {"a": strings.Repeat("x", 4097)}, {"z": "/bin/z"}} {
		if _, err := std.ToolsOut([]string{"a"}, bad); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
	for _, names := range [][]string{nil, {"a b"}, {"-x"}, {"a", "a"}, make([]string, 65)} {
		if err := std.CheckToolNames(names); err == nil {
			t.Errorf("%q: no error", names)
		}
	}
}

func FuzzToolsOut(f *testing.F) {
	f.Add("a", "/bin/a")
	f.Add("a", "x\ny")
	f.Fuzz(func(t *testing.T, name, path string) {
		out, err := std.ToolsOut([]string{name}, map[string]string{name: path})
		if err == nil && (strings.ContainsAny(out.Paths[name], "\n\r") || len(out.Paths[name]) > 4096) {
			t.Fatalf("accepted %q", path)
		}
	})
}

func TestAwkEnvPreservesBackslashes(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no POSIX sh here")
	}
	if _, err := exec.LookPath("awk"); err != nil {
		t.Skip("no awk here")
	}
	svcBytes, err := os.ReadFile(filepath.Join("sh", "service.sh"))
	if err != nil {
		t.Fatal(err)
	}
	// Run the real runlevels() definition from service.sh against a stub
	// rc-update emitting a unit name with a backslash escape sequence.
	var runlevelsLine string
	for _, line := range strings.Split(string(svcBytes), "\n") {
		if strings.HasPrefix(line, "runlevels()") {
			runlevelsLine = line
			break
		}
	}
	if runlevelsLine == "" {
		t.Fatal("runlevels() not found in sh/service.sh")
	}
	bin := t.TempDir()
	stub := filepath.Join(bin, "rc-update")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nprintf '%s\\n' 'dev-disk-by\\x2duuid | default boot'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	script := `set -eu
name='dev-disk-by\x2duuid'
` + runlevelsLine + `
runlevels
`
	cmd := exec.Command("sh", "-c", script)
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("service.sh runlevels failed: %v\n%s", err, out)
	}
	if got := strings.TrimSpace(string(out)); got != "default\nboot" {
		t.Fatalf("runlevels output = %q, want %q", got, "default\nboot")
	}

	getentBytes, err := os.ReadFile(filepath.Join("sh", "getent.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(getentBytes), "awk -v") || strings.Contains(string(getentBytes), "awk -F: -v") {
		t.Fatal("sh/getent.sh still passes keys to awk via -v")
	}
}

type failedUpload struct {
	sdktest.Shell
	dir string
}

func (u *failedUpload) Put(_ context.Context, _ *fleet.Host, _ string, f *pluginv1.PutHeader, _ io.Reader) error {
	u.dir = filepath.Dir(f.GetPath())
	return fmt.Errorf("upload interrupted")
}

func TestUnpackCleansFailedUpload(t *testing.T) {
	b := newBench(t)
	if err := os.WriteFile(filepath.Join(b.env.Root, "upload.tar"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	u := new(failedUpload)
	_, err := b.course(u, fmt.Sprintf(`file.unpack(h, src = "upload.tar", dest = %q, creates = %q)`, b.work+"/out", b.work+"/out/app"))
	if err == nil || !strings.Contains(err.Error(), "upload interrupted") || u.dir == "" {
		t.Fatalf("expected failed upload: %v", err)
	}
	if _, err := os.Stat(u.dir); !os.IsNotExist(err) {
		t.Fatalf("staging directory %q: %v", u.dir, err)
	}
}

func TestLocalRead(t *testing.T) {
	b := newBench(t)
	if err := os.MkdirAll(filepath.Join(b.env.Root, "cloud"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(b.env.Root, "cloud", "user-data.yaml"), []byte("#cloud-config\n\xff"), 0o600); err != nil {
		t.Fatal(err)
	}
	b.want("[\"#cloud-config\\n\uFFFD\", False, \"local_file\"]",
		`local.read(src = "cloud/user-data.yaml").out.content`,
		`local.read(src = "cloud/user-data.yaml").changed`,
		`kind(local.read, src = "missing")`)
}

func TestLocalWrite(t *testing.T) {
	b := newBench(t)
	root := b.env.Root
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "out")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "kept"), []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	b.want(`[True, "+++ .state/x", False, "local_file", "mine\n", "local_file", True, "new\n", False, "local_file", True, "local_file", "local_file", "local_file", "local_file", "invalid_argument", "invalid_argument"]`,
		`local.write(dest = ".state/known_hosts", content = "a key\n", mode = "0600").changed`,
		`[l for l in local.write(dest = ".state/x", content = "x\n").diff.splitlines() if l.startswith("+++")][0].split("\t")[0]`,
		`local.write(dest = ".state/known_hosts", content = "a key\n", mode = "0600").changed`,
		`kind(local.write, dest = "kept", content = "new\n")`,
		`local.read(src = "kept").out.content`,
		`kind(local.write, dest = "kept", content = "mine\n", mode = "0600")`,
		`local.write(dest = "kept", content = "new\n", overwrite = True).changed`,
		`local.read(src = "kept").out.content`,
		`local.write(dest = "kept", content = "new\n").changed`,
		`kind(local.write, dest = ".state", content = "x", overwrite = True)`,
		`local.write(dest = "sub/../kept", content = "new\n", mode = "0600", overwrite = True).changed`,
		`kind(local.write, dest = "../escape", content = "x")`,
		`kind(local.write, dest = "/tmp/escape", content = "x")`,
		`kind(local.write, dest = "out/escape", content = "x")`,
		`kind(local.write, dest = "", content = "x")`,
		`kind(local.write, dest = "f", content = "x", mode = "4755")`,
		`kind(local.write, dest = "f", content = "x", mode = "rw")`)
	if err := os.WriteFile(filepath.Join(root, "s"), []byte("hush"), 0o600); err != nil {
		t.Fatal(err)
	}
	b.want(`["local.write.content: want string, got secret"]`,
		`attempt(local.write, dest = "w", content = secret("file:`+root+`/s")).error.message`)
	if runtime.GOOS != "windows" && os.Getuid() != 0 {
		if err := os.Mkdir(filepath.Join(root, "ro"), 0o500); err != nil {
			t.Fatal(err)
		}
		b.want(`["local_file"]`, `kind(local.write, dest = "ro/f", content = "x")`)
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Errorf("written outside the project: %v", entries)
	}
	fi, err := os.Stat(filepath.Join(root, ".state", "known_hosts"))
	if err != nil {
		t.Fatal(err)
	}
	di, err := os.Stat(filepath.Join(root, ".state"))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && (fi.Mode().Perm() != 0o600 || di.Mode().Perm() != 0o700) {
		t.Errorf("modes %v and %v, want 0600 and 0700", fi.Mode().Perm(), di.Mode().Perm())
	}
	if left, _ := filepath.Glob(filepath.Join(root, ".state", ".*.sidera-*")); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
}

package remote

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/iotest"

	"github.com/dihedron/sidera/internal/lang"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

// local runs commands on this machine, behind a login shell that talks.
func local(env ...string) Runner {
	return func(ctx context.Context, command string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
		c := exec.CommandContext(ctx, "sh", "-c", "echo noise; "+command)
		c.Stdin, c.Stdout, c.Stderr, c.Env = stdin, stdout, stderr, append(os.Environ(), env...)
		err := c.Run()
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return exit.ExitCode(), nil
		}
		return 0, err
	}
}

// shells are the ones of this machine that srlib claims to support.
func shells(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	for name, argv := range map[string]string{"dash": "dash", "bash": "bash --posix", "busybox": "busybox sh", "ksh": "ksh"} {
		if _, err := exec.LookPath(name); err == nil {
			out[name] = argv
		}
	}
	if len(out) == 0 || os.Getuid() < 0 {
		t.Skip("no POSIX shell here")
	}
	return out
}

func kindOf(err error) string {
	var oe *lang.OpError
	if errors.As(err, &oe) {
		return oe.Kind
	}
	return ""
}

func TestExecEveryShell(t *testing.T) {
	for name, sh := range shells(t) {
		t.Run(name, func(t *testing.T) {
			tg := &Target{Run: local(), shell: sh}
			r, err := tg.Exec(t.Context(), "", &pluginv1.ExecRequest{
				Script: testFile("every-shell.sh"),
				Args:   []string{"a 'q' $HOME", "", "line\nbreak \\ é"},
				Env:    map[string]string{"V": "it's"},
			})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, rec := range r.GetRecords() {
				got = append(got, rec.GetType()+" "+rec.GetKey()+"="+string(rec.GetValue()))
			}
			want := []string{"out args=3|a 'q' $HOME||line\nbreak \\ é", "out env=it's", "out captured=è\ntwo lines", "out sub=sub", "changed -=true", "diff -=- a\n+ b", "warn -=careful"}
			if !slices.Equal(got, want) {
				t.Errorf("records %q\n   want %q", got, want)
			}
			if r.GetExitCode() != 7 || string(r.GetStdout()) != "raw étail\n" || string(r.GetStderr()) != "err\n" || r.GetTruncated() {
				t.Errorf("%d %q %q", r.GetExitCode(), r.GetStdout(), r.GetStderr())
			}

			// standard input arrives whole, whatever is in it
			data := append(bytes.Repeat([]byte("0123456789\n\x00\xff"), 20000), '\n')
			r, err = tg.Exec(t.Context(), "", &pluginv1.ExecRequest{Script: "cat", Stdin: data})
			if err != nil || !bytes.Equal(r.GetStdout(), data) {
				t.Errorf("stdin: %d bytes of %d, %v", len(r.GetStdout()), len(data), err)
			}
		})
	}
}

func TestLibraryEveryShell(t *testing.T) {
	for name, sh := range shells(t) {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			tg := &Target{Run: local(), shell: sh}
			run := func(script string, args ...string) (string, error) {
				res, err := tg.do(t.Context(), "", request{text: script, args: args}, nil, io.Discard)
				if err != nil {
					t.Fatalf("%s: %v", script, err)
				}
				return res.out("x"), res.err()
			}
			file := filepath.Join(dir, "a b")
			if err := os.WriteFile(file, []byte("abc"), 0o640); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(file, 0o640); err != nil {
				t.Fatal(err)
			}
			const sum = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
			// hide shadows tools, so that the fallbacks run
			hide := func(names string) string {
				return `command() { [ "$1" = -v ] && case " ` + names + ` " in *" $2 "*) return 1;; esac; unset -f command 2>/dev/null; command "$@"; r=$?; return $r; }
sr_have() { case " ` + names + ` " in *" $1 "*) return 1;; esac; command -v "$1" >/dev/null 2>&1; }
`
			}
			// what chcon was told, with T for the temporary file
			// chcon reports by itself: sr_write_atomic is a subshell
			const selinux = `selinuxenabled() { :; }; matchpathcon() { echo system_u:object_r:etc_t:s0; }
chcon() { sr_emit out x "chcon $1 $2 T"; }
`
			for script, want := range map[string]string{
				`sr_emit out x "$(sr_sha256 "$1")"`:                                                                                                  sum,
				hide("sha256sum") + `sr_emit out x "$(sr_sha256 "$1")"`:                                                                              sum,
				hide("sha256sum shasum") + `sr_emit out x "$(sr_sha256 "$1")"`:                                                                       sum,
				hide("sha256sum shasum openssl") + `sr_emit out x "$(sr_sha256 "$1")"`:                                                               sum,
				`set -- $(sr_stat "$1"); sr_emit out x "$1 $4"`:                                                                                      "640 3",
				`stat() { return 1; }; set -- $(sr_stat "$1"); sr_emit out x "$1 $4"`:                                                                "640 3",
				`stat() { return 1; }; set -- $(sr_stat /tmp); sr_emit out x "$1"`:                                                                   "1777",
				`stat() { return 1; }; set -- $(sr_stat /usr/bin/passwd); sr_emit out x "$1"`:                                                        modeOf("/usr/bin/passwd"),
				`t=$(sr_mktemp "$2"); set -- $(sr_stat "$t"); sr_emit out x "$1 $4"`:                                                                 "600 0",
				`t=$(sr_mktemp -d "$2"); set -- $(sr_stat "$t"); sr_emit out x "$1"`:                                                                 "700",
				`sr_have() { return 1; }; t=$(sr_mktemp "$2"); u=$(sr_mktemp "$2"); [ "$t" != "$u" ]; set -- $(sr_stat "$u"); sr_emit out x "$1 $4"`: "600 0",
				`sr_have() { return 1; }; t=$(sr_mktemp -d "$2"); set -- $(sr_stat "$t"); sr_emit out x "$1"`:                                        "700",
				`echo hi | sr_write_atomic "$2/new" 604; set -- $(sr_stat "$2/new"); sr_emit out x "$1 $4"`:                                          "604 3",
				selinux + `: >"$2/old"; sr_write_atomic "$2/old" 604 <"$1"`:                                                                          "chcon --reference=" + dir + "/old -- T",
				selinux + `sr_write_atomic "$2/label" 604 <"$1"`:                                                                                     "chcon -- system_u:object_r:etc_t:s0 T",
				selinux + `matchpathcon() { echo "<<none>>"; }; sr_label "$2" "$2"; sr_emit out x none`:                                              "none",
				selinux + `chcon() { return 1; }; sr_label "$1" "$2"; sr_label "$2" "$2"; sr_emit out x ok`:                                          "ok",
				`id() { echo 0; }; sr_stat() { echo "1777 0 0 0"; }; sr_trusted_parent /tmp/no-such-file 0:0 new; sr_emit out x ok`:                  "ok",
				`id() { echo 0; }; sr_stat() { echo "2775 0 50 0"; }; sr_trusted_parent /etc/file; sr_emit out x ok`:                                 "ok",
				`sr_have() { [ "$1" != readlink ]; }; ln -s "a b" "$2/rl"; sr_emit out x "$(sr_readlink "$2/rl")"; rm "$2/rl"`:                       "a b",
				`sr_emit out x "$(sr_dirname /a) $(sr_dirname a) $(sr_dirname /a/b)"`:                                                                "/ . /a",
				`sr_have() { [ "$1" = apk ]; }; sr_emit out x "$(sr_pkg_manager)"`:                                                                   "apk",
				`sr_have() { [ "$1" = sv ]; }; sv() { sr_emit out x "$*"; }; sr_service no-such-service reload`:                                      "",
				`sr_have() { [ "$1" = curl ]; }; curl() { sr_emit out x "$5"; }; sr_fetch HtTpS://x /y`:                                              "=https",
				`sr_have() { [ "$1" = curl ]; }; curl() { echo "$@" >&2; }; sr_fetch http://x /y; sr_emit out x ok`:                                  "ok",
				`sr_have() { [ "$1" = wget ]; }; wget() { echo "$@" >&2; }; sr_fetch http://x /y; sr_emit out x ok`:                                  "ok",
				`sr_have() { [ "$1" = wget ]; }; wget() { echo "$@" >&2; }; sr_fetch https://x /y sum; sr_emit out x ok`:                             "ok",
			} {
				got, err := run(script, file, dir)
				if want == "" && err != nil { // sv cannot report: its descriptor 3 is closed
					continue
				}
				if err != nil || got != want {
					t.Errorf("%s\n got %q, %v\nwant %q", script, got, err, want)
				}
			}
			for script, kind := range map[string]string{
				`sr_have() { return 1; }; x=$(sr_sha256 "$1")`:                                                         KindMissingTool,
				`sr_have() { return 1; }; sr_pkg_manager`:                                                              KindMissingTool,
				`sr_have() { [ "$1" = wget ]; }; wget() { return 0; }; sr_fetch https://x /y`:                          KindMissingTool,
				`sr_have() { [ "$1" = wget ]; }; wget() { return 0; }; sr_fetch https://x /y ""`:                       KindMissingTool,
				`sr_have() { return 1; }; sr_fetch a b`:                                                                KindMissingTool,
				`id() { echo 0; }; sr_stat() { [ "$1" = /tmp ] && echo "1777 0 0 0"; }; sr_trusted_parent /tmp/./file`: "precondition",
				`id() { echo 0; }; sr_stat() { echo "777 0 0 0"; }; sr_trusted_parent /etc/file`:                       "precondition",
				`id() { echo 0; }; sr_stat() { echo "775 0 1000 0"; }; sr_trusted_parent /etc/file`:                    "precondition",
				`id() { echo 0; }; sr_stat() { echo "775 0 100 0"; }; sr_trusted_parent /etc/file`:                     "precondition",
				`id() { echo 0; }; sr_stat() { echo "755 1 0 0"; }; sr_trusted_parent /etc/file`:                       "precondition",
				`id() { echo 0; }; sr_stat() { echo "1777 0 0 0"; }; sr_trusted_parent /tmp/no-such-dir/file '' new`:   "precondition",
				`id() { echo 0; }; sr_stat() { echo "1777 0 0 0"; }; sr_trusted_parent /tmp/file nobody new`:           "precondition",
				`id() { echo 0; }; sr_stat() { echo "1777 0 0 0"; }; sr_trusted_parent /tmp/. '' new`:                  "precondition",
				`sr_fail "no such user" precondition`:                                                                  "precondition",
				`sr_fail oops`:                                                                                         "error",
				`echo x | sr_write_atomic "$2" 644`:                                                                    "precondition",
				`echo x | sr_write_atomic "$2/no/dir/f" 644`:                                                           "error",
				`echo x | sr_write_atomic "$2/f" 644 "" bad-sum`:                                                       "error",
				`false`:         "error",
				`echo "$UNSET"`: "error",
				`if then`:       "",
			} {
				if kind == "" {
					if _, err := tg.do(t.Context(), "", request{text: script}, nil, io.Discard); kindOf(err) != KindProtocol {
						t.Errorf("%s: %v", script, err)
					}
					continue
				}
				if _, err := run(script, file, dir); kindOf(err) != kind {
					t.Errorf("%s: %v (%s), want %s", script, err, kindOf(err), kind)
				}
			}
			left, err := filepath.Glob(filepath.Join(dir, ".sr.*"))
			if err != nil || len(left) != 5 { // those the scripts above made by hand
				t.Errorf("temporary files: %v, %v", left, err)
			}
		})
	}
}

func modeOf(file string) string {
	out, err := exec.Command("stat", "-c", "%a", file).Output()
	if err != nil {
		return "missing"
	}
	return strings.TrimSpace(string(out))
}

func TestPutGet(t *testing.T) {
	for name, sh := range shells(t) {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			runs := 0
			tg := &Target{shell: sh, Run: func(ctx context.Context, c string, in io.Reader, out, e io.Writer) (int, error) {
				runs++
				return local()(ctx, c, in, out, e)
			}}
			file := filepath.Join(dir, "f 'x'")
			data := bytes.Repeat([]byte("\x00\xff\n@@SR:"), 300000)
			put := func(d []byte, mode uint32) error {
				return tg.Put(t.Context(), "", &pluginv1.PutHeader{Path: file, Mode: mode}, bytes.NewReader(d))
			}
			if err := put(data, 0o604); err != nil {
				t.Fatal(err)
			}
			if runs != 2 {
				t.Errorf("%d runs", runs)
			}
			if b, err := os.ReadFile(file); err != nil || !bytes.Equal(b, data) {
				t.Fatalf("%d bytes, %v", len(b), err)
			}
			if err := put(data, 0o600); err != nil || runs != 3 {
				t.Errorf("the same content again: %v, %d runs", err, runs)
			}
			if fi, err := os.Stat(file); err != nil || fi.Mode().Perm() != 0o600 {
				t.Errorf("%v, %v", fi, err)
			}
			var b bytes.Buffer
			if err := tg.Get(t.Context(), "", file, &b); err != nil || !bytes.Equal(b.Bytes(), data) {
				t.Errorf("Get: %d bytes, %v", b.Len(), err)
			}
			if err := tg.Get(t.Context(), "", "no-such-file", &b); kindOf(err) != "precondition" {
				t.Errorf("Get of a missing file: %v", err)
			}
			// a source that breaks halfway leaves the file alone
			broken := io.MultiReader(strings.NewReader("half"), iotest.ErrReader(errors.New("cut")))
			if err := tg.Put(t.Context(), "", &pluginv1.PutHeader{Path: file, Mode: 0o600}, broken); err == nil {
				t.Error("stored half a file")
			}
			if err := put([]byte("x"), 0o600); err != nil {
				t.Error(err)
			}
			if err := tg.Put(t.Context(), "", &pluginv1.PutHeader{Path: dir, Mode: 0o600}, strings.NewReader("x")); kindOf(err) != "precondition" {
				t.Errorf("Put over a directory: %v", err)
			}
		})
	}
}

// fakeSudo is a sudo that asks for a password unless told not to, and a doas
// that never does.
var fakeSudo = testFile("fake-sudo.sh")

func TestBecome(t *testing.T) {
	for name, sh := range shells(t) {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			log := filepath.Join(dir, "log")
			for _, n := range []string{"sudo", "doas"} {
				if err := os.WriteFile(filepath.Join(dir, n), []byte(fakeSudo), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			env := []string{"LOG=" + log}
			exec := func(tg *Target, env []string) (*pluginv1.ExecResponse, error) {
				t.Helper()
				tg.Run, tg.shell, tg.becomePath = local(env...), sh, dir
				r, err := tg.Exec(t.Context(), "app", &pluginv1.ExecRequest{Script: `cat; sr_emit out n "$#"`, Args: []string{"a"}, Stdin: []byte("data")})
				if err == nil && (string(r.GetStdout()) != "data" || len(r.GetRecords()) != 1) {
					t.Errorf("%+v", r)
				}
				return r, err
			}
			for _, c := range []struct {
				tg  *Target
				env []string
			}{
				{&Target{}, env},
				{&Target{Method: "doas"}, env},
				{&Target{Password: []byte("p 'w")}, env},
				{&Target{Password: []byte("p 'w")}, append(env, "NOPASSWD=1")}, // not asked: it must not reach the script
			} {
				if _, err := exec(c.tg, c.env); err != nil {
					t.Error(err)
				}
			}
			if _, err := exec(&Target{Password: []byte("wrong")}, env); kindOf(err) != KindBecome || !strings.Contains(err.Error(), "try again") {
				t.Errorf("wrong password: %v", err)
			}
			// password without script stdin uses cat instead of byte-by-byte dd
			tgNoStdin := &Target{Password: []byte("p 'w"), Run: local(env...), shell: sh, becomePath: dir}
			if r, err := tgNoStdin.Exec(t.Context(), "app", &pluginv1.ExecRequest{Script: `sr_emit out ok yes`}); err != nil || len(r.GetRecords()) != 1 {
				t.Errorf("become without stdin: %v, %v", r, err)
			}
			b, err := os.ReadFile(log)
			want := "sudo -n -u app\ndoas -n -u app\n" + strings.Repeat("sudo -k -S -u app\n", 4)
			if err != nil || string(b) != want {
				t.Errorf("log %q, %v", b, err)
			}
		})
	}
}

func TestAssembleRefuses(t *testing.T) {
	for want, r := range map[string]request{
		"interpreter \"perl\"":     {interpreter: "perl"},
		"variable name":            {env: map[string]string{"A-B": ""}},
		"IFS":                      {env: map[string]string{"IFS": "/"}},
		"NUL":                      {args: []string{"\x00"}},
		"doas cannot take":         {become: become{Method: "doas", User: "a", Password: []byte("x")}},
		"password cannot be typed": {become: become{Method: "sudo", User: "a", Password: []byte("x\ny")}},
	} {
		if _, err := assemble(r); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("got %v, want %s", err, want)
		}
	}
	if _, err := (&Target{}).Features(t.Context(), []string{"-v"}); err == nil {
		t.Error("probed an option")
	}
	a, err := assemble(request{text: "true", become: become{Method: "sudo", User: "root", Password: []byte("pw")}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(a.command, a.nonce) {
		t.Errorf("command leaks SR_NONCE: %s", a.command)
	}
	if strings.Contains(a.command, "$PATH") || !strings.Contains(a.command, "PATH="+path+";") {
		t.Errorf("elevate should use fixed safe PATH: %s", a.command)
	}
}

func TestFeaturesAndBash(t *testing.T) {
	shells(t)
	tg := &Target{Run: local()}
	f, err := tg.Features(t.Context(), []string{"sed", "no-such-tool"})
	if err != nil || len(f) != 1 || !strings.HasSuffix(f["sed"], "/sed") {
		t.Errorf("%v, %v", f, err)
	}
	if _, err := exec.LookPath("bash"); err == nil {
		r, err := tg.Exec(t.Context(), "", &pluginv1.ExecRequest{Interpreter: "bash", Script: `a=(1 2); echo "${a[1]}"`})
		if err != nil || string(r.GetStdout()) != "2\n" {
			t.Errorf("%v, %v", r, err)
		}
		// UTF-8 LC_ALL from caller env must not break byte-length record framing
		r, err = tg.Exec(t.Context(), "", &pluginv1.ExecRequest{
			Interpreter: "bash", Env: map[string]string{"LC_ALL": "C.UTF-8"},
			Script: `sr_emit out word "café"; printf '%s' "$LC_ALL"`,
		})
		if err != nil || len(r.GetRecords()) != 1 || string(r.GetRecords()[0].GetValue()) != "café" || string(r.GetStdout()) != "C.UTF-8" {
			t.Errorf("bash UTF-8 LC_ALL: %v, %v", r, err)
		}
	}
	// no noise is dropped from a raw command, and it has no library
	r, err := tg.Exec(t.Context(), "", &pluginv1.ExecRequest{Interpreter: "raw", Script: "cat; sr_have sh; exit 3", Stdin: []byte("in")})
	if err != nil || string(r.GetStdout()) != "noise\nin" || r.GetExitCode() != 3 || len(r.GetStderr()) == 0 {
		t.Errorf("raw: %v, %v", r, err)
	}
	if _, err := tg.Exec(t.Context(), "root", &pluginv1.ExecRequest{Interpreter: "raw", Script: "id"}); err == nil {
		t.Error("a raw command as another user")
	}
	// lease_release ignores symlinks and non-numeric expiry without crashing
	leaseRoot := t.TempDir()
	realDir := filepath.Join(leaseRoot, "real")
	if err := os.Mkdir(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realDir, "holder"), []byte("9999999999 run1 me\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(leaseRoot, "link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	if _, err := tg.own(t.Context(), "", "lease_release", nil, io.Discard, "run1", linkDir); err != nil {
		t.Errorf("lease_release on symlink: %v", err)
	}
	if _, err := os.Stat(realDir); err != nil {
		t.Errorf("symlink target removed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(realDir, "holder"), []byte("notanumber run1 me\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := tg.own(t.Context(), "", "lease_release", nil, io.Discard, "run1", realDir); err != nil {
		t.Errorf("lease_release on non-numeric expiry: %v", err)
	}
	// two connections of one run to one host release its lease at once
	for range 20 {
		if err := os.WriteFile(filepath.Join(realDir, "holder"), []byte("9999999999 run1 me\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		for range 2 {
			wg.Go(func() {
				if _, err := tg.own(t.Context(), "", "lease_release", nil, io.Discard, "run1", realDir); err != nil {
					t.Errorf("lease_release twice at once: %v", err)
				}
			})
		}
		wg.Wait()
		if err := os.Mkdir(realDir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	r, err = tg.Exec(t.Context(), "", &pluginv1.ExecRequest{Script: "head -c 1500000 /dev/zero; sr_changed"})
	if err != nil || !r.GetTruncated() || len(r.GetStdout()) != MaxOutput || len(r.GetRecords()) != 1 {
		t.Errorf("long output: %d bytes, %v", len(r.GetStdout()), err)
	}
}

// Every scriptlet passes shellcheck behind srlib, as it runs.
func TestShellcheck(t *testing.T) {
	bin, err := exec.LookPath("shellcheck")
	if err != nil {
		t.Skip("no shellcheck here: CI has it")
	}
	if len(script("srlib")) > 32<<10 {
		t.Error("srlib is larger than 32 KiB")
	}
	all, err := scripts.ReadDir("sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range all {
		src := "#!/bin/sh\nSR_NONCE=x\n" + script("srlib")
		if f.Name() != "srlib.sh" {
			src += script(strings.TrimSuffix(f.Name(), ".sh"))
		}
		c := exec.Command(bin, "-s", "sh", "-")
		c.Stdin = strings.NewReader(src)
		if out, err := c.CombinedOutput(); err != nil {
			t.Errorf("%s: %s", f.Name(), out)
		}
	}
}

// --- The parser ---

const nonce = "n0nce"

func parse(t testing.TB, in []byte, step int) (string, []*pluginv1.Record, error) {
	t.Helper()
	var raw bytes.Buffer
	p := newParser(nonce, &raw)
	for len(in) > 0 {
		n := min(step, len(in))
		if _, err := p.Write(in[:n]); err != nil {
			t.Fatal(err)
		}
		in = in[n:]
	}
	err := p.close()
	return raw.String(), p.records, err
}

func TestParser(t *testing.T) {
	const begin = "@@SR:n0nce begin - 0\n\n"
	for _, step := range []int{1, 2, 7, 1 << 20} {
		for in, want := range map[string]string{
			"noise" + begin + "a":                                    "a",
			begin + "a@@SR:n0nce out k 3\nx\ny\nb":                   "ab|out k=x\ny",
			begin + "@@SR:other out k 1\nx\n":                        "@@SR:other out k 1\nx\n",
			begin + "a@@SR:n0nc":                                     "a@@SR:n0nc",
			begin + "@@SR:n0nce out k 21\n@@SR:n0nce out j 1\nz\n\n": "|out k=@@SR:n0nce out j 1\nz\n",
		} {
			raw, recs, err := parse(t, []byte(in), step)
			got := raw
			for _, r := range recs {
				got += "|" + r.GetType() + " " + r.GetKey() + "=" + string(r.GetValue())
			}
			if err != nil || got != want {
				t.Errorf("step %d, %q:\n got %q, %v\nwant %q", step, in, got, err, want)
			}
		}
		for _, in := range []string{
			"@@SR:n0nce oops k 1\nx\n", "@@SR:n0nce out k 1\nxy\n", "@@SR:n0nce out k 5\nxy", "@@SR:n0nce out k",
			"@@SR:n0nce out k 999999999\n", "@@SR:n0nce " + strings.Repeat("x", maxHeader+1),
		} {
			if _, _, err := parse(t, []byte(begin+in), step); !errors.Is(err, errProtocol) {
				t.Errorf("step %d, %.40q: %v", step, in, err)
			}
		}
	}
	p := newParser(nonce, writerFunc(func([]byte) (int, error) { return 0, errors.New("full") }))
	_, _ = p.Write([]byte(begin + "data"))
	if err := p.close(); err == nil || errors.Is(err, errProtocol) {
		t.Errorf("a raw writer that fails: %v", err)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(b []byte) (int, error) { return f(b) }

// FuzzParser: the output of a target is untrusted. Whatever it is and
// however it arrives, the result is the same; without the nonce there is
// never a record, and nothing is lost.
func FuzzParser(f *testing.F) {
	f.Add([]byte("a@@SR:n0nce out k 3\nx\ny\nb"), 3)
	f.Add([]byte("@@SR:n0nc@@SR:n0nce changed - 4\ntrue\n"), 1)
	f.Fuzz(func(t *testing.T, in []byte, step int) {
		in = append([]byte("@@SR:n0nce begin - 0\n\n"), in...)
		raw, recs, err := parse(t, in, len(in))
		raw2, recs2, err2 := parse(t, in, max(1, step%64))
		if (err == nil) != (err2 == nil) || err == nil && (raw != raw2 || len(recs) != len(recs2)) {
			t.Fatalf("%q, %d records, %v in one piece; %q, %d records, %v in pieces", raw, len(recs), err, raw2, len(recs2), err2)
		}
		if body := in[22:]; !bytes.Contains(body, []byte("@@SR:n0nce ")) && (err != nil || raw != string(body) || len(recs) != 0) {
			t.Fatalf("plain output %q became %q, %d records, %v", body, raw, len(recs), err)
		}
	})
}

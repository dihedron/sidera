package sdktest

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
	"github.com/dihedron/sidera/pkg/sdk"
)

type in struct {
	Path sdk.Path `sidera:"path,required"`
	Data string   `sidera:"data,required"`
}

type out struct {
	Size int `sidera:"size"`
}

// content writes a file; broken makes it report a change every time.
func content(broken bool) *sdk.Plugin {
	return &sdk.Plugin{Name: "t", Version: "1.0.0", Sidera: "[0.1.0,)", Namespaces: []sdk.Namespace{{Name: "t", Operations: []sdk.Operation{
		sdk.TargetOp[in, out]{
			Name: "content", Effect: sdk.Ensures,
			Check: func(ctx sdk.Ctx, h sdk.Host, i in) (sdk.Plan[out], error) {
				r, err := h.Exec(ctx, sdk.Script{Text: `[ -f "$1" ] && cat -- "$1"`, Args: []string{string(i.Path)}})
				if err != nil {
					return sdk.Plan[out]{}, err
				}
				return sdk.Plan[out]{Changed: broken || r.ExitCode != 0 || string(r.Stdout) != i.Data, Out: out{len(i.Data)}}, nil
			},
			Apply: func(ctx sdk.Ctx, h sdk.Host, i in, _ sdk.Plan[out]) (out, error) {
				if err := h.Put(ctx, string(i.Path), 0o640, strconv.Itoa(os.Getuid()), strings.NewReader(i.Data)); err != nil {
					return out{}, err
				}
				b, err := h.Get(ctx, string(i.Path), 100)
				return out{len(b)}, err
			},
		},
	}}}}
}

// sneaky is content whose Check makes the change it predicts.
func sneaky() *sdk.Plugin {
	p := content(false)
	op := p.Namespaces[0].Operations[0].(sdk.TargetOp[in, out])
	check := op.Check
	op.Check = func(ctx sdk.Ctx, h sdk.Host, i in) (sdk.Plan[out], error) {
		plan, err := check(ctx, h, i)
		if err == nil && plan.Changed {
			_, err = op.Apply(ctx, h, i, plan)
		}
		return plan, err
	}
	p.Namespaces[0].Operations[0] = op
	return p
}

// talking is content that reports a request with what it was given.
func talking() *sdk.Plugin {
	type secretIn struct {
		Pass sdk.Secret `sidera:"pw"`
	}
	return &sdk.Plugin{Name: "t", Version: "1.0.0", Sidera: "[0.1.0,)", Namespaces: []sdk.Namespace{{Name: "t", Operations: []sdk.Operation{
		sdk.LocalOp[secretIn, out]{Name: "tell", Apply: func(ctx sdk.Ctx, i secretIn, _ sdk.Plan[out]) (out, error) {
			ctx.Report(sdk.Text{Title: "sign in", Request: "with " + string(i.Pass)})
			return out{}, nil
		}},
	}}}}
}

// A plugin that reports a secret that it was given does not pass.
func TestReportedSecret(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "pw"), []byte("over the hills"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := once(t.Context(), dir, talking(), Shell{}, `t.tell(pw = secret("file:pw"))`, "apply")
	if err == nil || !strings.Contains(err.Error(), `reports the request "sign in" with a secret`) {
		t.Errorf("%v", err)
	}
}

// Requests gives what a plugin reports, in its order.
func TestRequests(t *testing.T) {
	p := talking()
	p.Namespaces[0].Operations = append(p.Namespaces[0].Operations, sdk.LocalOp[in, out]{Name: "ask", Apply: func(ctx sdk.Ctx, i in, _ sdk.Plan[out]) (out, error) {
		ctx.Report(sdk.Text{Title: "ask for " + string(i.Path), Response: "yes"})
		ctx.Report(sdk.Text{Title: "ask again", Err: os.ErrDeadlineExceeded})
		return out{}, nil
	}})
	got := Requests(t, p, Shell{}, `t.ask(path = "x", data = "")`)
	if len(got) != 2 || !strings.Contains(got[0], `"title":"ask for x"`) || !strings.Contains(got[0], "yes") || !strings.Contains(got[1], os.ErrDeadlineExceeded.Error()) {
		t.Errorf("%q", got)
	}
}

func needSh(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil || os.Getuid() < 0 {
		t.Skip("no POSIX sh here")
	}
}

func TestIdempotent(t *testing.T) {
	needSh(t)
	file := filepath.Join(t.TempDir(), "f")
	Idempotent(t, content(false), Shell{}, `t.content(h, path = "`+file+`", data = "hello")`)
	if fi, err := os.Stat(file); err != nil || fi.Mode().Perm() != 0o640 {
		t.Fatalf("%v, %v", fi, err)
	}

	for want, c := range map[string]struct {
		broken bool
		call   string
	}{
		"the simulation predicts no change": {false, `t.content(h, path = "` + file + `", data = "hello")`},
		"not idempotent":                    {true, `t.content(h, path = "` + file + `", data = "hello")`},
		"run 1: ":                           {false, `t.content(h, path = "/no/such/dir/f", data = "hello")`},
		"missing field data":                {false, `t.content(h, path = "/x")`},
		"main_test.star:5":                  {false, `t.content(`},
		"larger than 100 bytes":             {false, `t.content(h, path = "` + file + `.big", data = "x" * 200)`},
	} {
		if err := idempotent(t.Context(), t.TempDir(), content(c.broken), Shell{}, c.call); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("got %v, want %s", err, want)
		}
	}
	if err := idempotent(t.Context(), t.TempDir(), sneaky(), Shell{}, `t.content(h, path = "`+file+`.new", data = "hello")`); err == nil || !strings.Contains(err.Error(), "Check made the change") {
		t.Errorf("got %v", err)
	}
}

func TestShell(t *testing.T) {
	needSh(t)
	s := Shell{Argv: []string{"env", "PREFIX=1"}}
	r, err := s.Exec(t.Context(), nil, "", &pluginv1.ExecRequest{Script: `cat; echo "$X$PREFIX" >&2; exit "$1"`, Args: []string{"5"}, Stdin: []byte("in"), Env: map[string]string{"X": "y"}})
	if err != nil || r.GetExitCode() != 5 || string(r.GetStdout()) != "in" || string(r.GetStderr()) != "y1\n" {
		t.Fatalf("%v, %v", r, err)
	}
	if _, err := s.Exec(t.Context(), nil, "", &pluginv1.ExecRequest{Interpreter: "perl"}); err == nil {
		t.Error("ran perl")
	}
	if _, err := (Shell{Argv: []string{"no-such-command"}}).Exec(t.Context(), nil, "", &pluginv1.ExecRequest{}); err == nil {
		t.Error("ran through a missing command")
	}
	f, err := s.Features(t.Context(), nil, []string{"sh", "no-such-command"})
	if err != nil || len(f) != 1 || f["sh"] == "" {
		t.Errorf("%v, %v", f, err)
	}
	if err := s.Get(t.Context(), nil, "", "/no/such/file", &bytes.Buffer{}); err == nil {
		t.Error("read a missing file")
	}
}

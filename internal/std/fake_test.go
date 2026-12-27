package std_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/dihedron/sidera/internal/event"
	"github.com/dihedron/sidera/internal/fleet"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
	"github.com/dihedron/sidera/pkg/sdk/sdktest"
)

// canned answers scriptlets by name with records: what they do to a system is
// proved in the lab.
type canned struct {
	sdktest.Shell
	mu      sync.Mutex
	answers map[string][]string // each "KEY=VALUE", or "changed", or "fail"; the last one again and again
	args    map[string][]string
	stdin   map[string]string
}

func (c *canned) Exec(_ context.Context, _ *fleet.Host, _ string, r *pluginv1.ExecRequest) (*pluginv1.ExecResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	name := r.GetName()
	c.args[name], c.stdin[name] = r.GetArgs(), string(r.GetStdin())
	all := c.answers[name]
	resp := &pluginv1.ExecResponse{}
	if len(all) == 0 {
		return resp, nil
	}
	if len(all) > 1 {
		c.answers[name] = all[1:]
	}
	for f := range strings.SplitSeq(all[0], " ") {
		k, v, _ := strings.Cut(f, "=")
		switch k {
		case "changed":
			resp.Records = append(resp.Records, &pluginv1.Record{Type: "changed", Key: "-", Value: []byte("true")})
		case "fail":
			resp.ExitCode = 1
			resp.Records = append(resp.Records, &pluginv1.Record{Type: "fail", Key: v, Value: []byte("it failed")})
		default:
			resp.Records = append(resp.Records, &pluginv1.Record{Type: "out", Key: k, Value: []byte(strings.NewReplacer("|", " ", ";", "\n").Replace(v))})
		}
	}
	return resp, nil
}

func TestScripted(t *testing.T) {
	b := newBench(t)
	if err := os.WriteFile(filepath.Join(b.env.Root, "h"), []byte("$6$x"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &canned{args: map[string][]string{}, stdin: map[string]string{}, answers: map[string][]string{
		"user": {"changed uid=7 gid=8 home=/h", "x=1"}, "group": {"gid=9"}, "package": {"changed versions=p|1.2-3 manager=apk", "versions=p|1;q| manager=apk"},
		"service": {"backend=openrc active=true enabled=false", "backend=systemd masked=true"}, "service_restart": {"backend=runit"}, "service_reload": {"fail=precondition"},
	}}
	got, err := b.course(c,
		`(lambda r: (r.changed, r.out.uid, r.out.gid, r.out.home))(user.user(h, name = "u", uid = 7, groups = ["a", "b"], password_hash = secret("file:`+b.env.Root+`/h")))`,
		`user.user(h, name = "u", state = "absent").out.uid`,
		`user.group(h, name = "g", gid = 9, system = True).out.gid`,
		`(lambda r: (r.changed, r.out.version, r.out.manager))(pkg.package(h, name = "p", version = "1.2", update_cache = True))`,
		`(lambda r: (r.changed, r.out.backend, r.out.active, r.out.enabled))(service.service(h, name = "s", state = "started", enabled = False))`,
		`(lambda r: (r.out.version, r.out.versions))(pkg.package(h, names = ["p", "q"], state = "latest"))`,
		`service.service(h, name = "s", state = "stopped", masked = True).out.masked`,
		`service.restart(h, name = "s").out.backend`,
		`kind(service.reload, h, name = "s")`,
		`system.hostname(h, name = "n").changed`)
	if want := `[(True, 7, 8, "/h"), -1, 9, (True, "1.2-3", "apk"), (False, "openrc", True, False), ("", {"p": "1", "q": ""}), True, "runit", "precondition", False]`; err != nil || got != want {
		t.Errorf("got  %s, %v\nwant %s", got, err, want)
	}
	for name, want := range map[string][]string{
		"user":    {"apply", "u", "absent", "", "", "-", "0", "", "", "", "0", "1", "0"},
		"group":   {"apply", "g", "present", "9", "1"},
		"package": {"apply", "latest", "", "0", "p", "q"},
		"service": {"apply", "s", "stopped", "", "0", "true"},
	} {
		if !slices.Equal(c.args[name], want) {
			t.Errorf("%s: got %q, want %q", name, c.args[name], want)
		}
	}
}

func TestReboot(t *testing.T) {
	b := newBench(t)
	c := &canned{args: map[string][]string{}, stdin: map[string]string{}, answers: map[string][]string{
		// still up, then down, then back
		"boot_id": {"id=one", "id=one", "fail=unreachable", "id=two"},
	}}
	call := func(args string) string { return `kind(system.reboot, h, _become = "root"` + args + `)` }
	if got, err := b.course(c, `system.reboot(h, _become = "root").out.seconds >= 4`); err != nil || got != "[True]" {
		t.Errorf("%s, %v", got, err)
	}
	if got, err := b.course(c, call(`, timeout = "1s"`)); err != nil || got != `["timeout"]` {
		t.Errorf("it never comes back: %s, %v", got, err)
	}
	for answer, want := range map[string]string{"id=": "precondition", "fail=unreachable": "unreachable"} {
		c.answers["boot_id"] = []string{answer}
		if got, err := b.course(c, call("")); err != nil || got != `["`+want+`"]` {
			t.Errorf("%s: %s, %v", answer, got, err)
		}
	}
}

type warnings []string

func (w *warnings) Write(e event.Event) error {
	if e.Type == event.Warn {
		*w = append(*w, fmt.Sprint(e.Attrs["msg"], ": ", e.Attrs["error"], e.Attrs["host"]))
	}
	return nil
}

func (w *warnings) Close() error { return nil }

// What cannot be cleaned up at the end is a warning: the run is over.
func TestTempdirLeft(t *testing.T) {
	b := newBench(t)
	var w warnings
	b.bus = event.NewBus("", nil, nil, &w)
	c := &canned{args: map[string][]string{}, stdin: map[string]string{}, answers: map[string][]string{
		"file_tempdir": {"", "", "fail=error"}, "file_set": {"fail=error"},
	}}
	got, err := b.course(c, `file.tempdir(h).out.path`, `file.tempdir(h).out.path`, `kind(file.tempdir, h)`)
	dirs := strings.Split(got, `"`)
	if err != nil || len(dirs) != 7 || dirs[1] == dirs[3] || dirs[5] != "error" || len(w) != 3 || w[0] != "cleaning up failed: file_set: exit code 1a" {
		t.Errorf("%s, %v, %q", got, err, w)
	}
	if want := []string{"absent", dirs[1], "1"}; !slices.Equal(c.args["file_set"], want) { // the last first
		t.Errorf("%q", c.args["file_set"])
	}
}

// Every scriptlet passes shellcheck behind srlib and its preludes, as it runs.
func TestShellcheck(t *testing.T) {
	bin, err := exec.LookPath("shellcheck")
	if err != nil {
		t.Skip("no shellcheck here: CI has it")
	}
	read := func(path string) string {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	files, err := filepath.Glob("sh/*.sh")
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	preludes := map[string][]string{
		"group": {"change"}, "user": {"change", "keep_out"}, "file_set": {"keep_out"}, "package": {"change"}, "hostname": {"change"},
		"service": {"change", "backend"}, "service_do": {"change", "backend"},
	}
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".sh")
		if name == "change" || name == "backend" || name == "keep_out" {
			continue // unused functions, alone
		}
		src := "#!/bin/sh\nSR_NONCE=x\n" + read("../remote/sh/srlib.sh")
		for _, p := range preludes[name] {
			src += read("sh/" + p + ".sh")
		}
		c := exec.Command(bin, "-s", "sh", "-")
		c.Stdin = strings.NewReader(src + read(f))
		if out, err := c.CombinedOutput(); err != nil {
			t.Errorf("%s: %s", name, out)
		}
	}
}

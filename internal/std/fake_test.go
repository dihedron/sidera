package std_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/dihedron/sidera/internal/event"
	"github.com/dihedron/sidera/internal/fleet"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
	"github.com/dihedron/sidera/pkg/sdk/sdktest"
)

// recordKey is what a record can have for a key, as internal/remote reads it.
var recordKey = regexp.MustCompile(`^[A-Za-z0-9_.+-]*$`)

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
			if !recordKey.MatchString(k) {
				return nil, fmt.Errorf("no scriptlet can report %q", k)
			}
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
		"user":    {"apply", "u", "absent", "", "", "-", "0", "", "", "", "0", "1", "0", "0"},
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
		"disk_filesystem": {"disk"}, "disk_lvm": {"disk"}, "disk_partitions": {"disk"}, "disk_list": {"disk"}, "swap": {"disk"},
		"service": {"change", "backend"}, "service_do": {"change", "backend"},
		"detach": {"detach_lib", "testdata/body"}, "detach_wait": {"detach_lib"}, "detach_end": {"detach_lib"},
	}
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".sh")
		if name == "change" || name == "backend" || name == "keep_out" || name == "disk" || name == "detach_lib" {
			continue // unused functions, alone
		}
		src := "#!/bin/sh\nSR_NONCE=x\n" + read("../remote/sh/srlib.sh")
		for _, p := range preludes[name] {
			dir := "sh/"
			if strings.HasPrefix(p, "testdata/") {
				dir = "" // what Go adds
			}
			src += read(dir + p + ".sh")
		}
		c := exec.Command(bin, "-s", "sh", "-")
		c.Stdin = strings.NewReader(src + read(f))
		if out, err := c.CombinedOutput(); err != nil {
			t.Errorf("%s: %s", name, out)
		}
	}
}

// calls gives the plans what a host would say; fstab and the files of
// parameters are not there. It returns the answer, and what ran, in order.
func (b *bench) calls(answers map[string][]string, expr string) (string, *canned) {
	b.t.Helper()
	c := &canned{args: map[string][]string{}, stdin: map[string]string{}, answers: map[string][]string{"file_stat": {"type=absent"}}}
	for k, v := range answers {
		c.answers[k] = v
	}
	got, err := b.course(c, expr)
	if err != nil {
		b.t.Errorf("%s: %v", expr, err)
	}
	return got, c
}

func TestMountPlans(t *testing.T) {
	b := newBench(t)
	const (
		linux = "os=Linux uid=0 user=root "
		at    = "mount=36|35|98:0|/|/srv/m|"
		tmpfs = "|-|tmpfs|tmpfs|rw"
		call  = `system.mount(h, path = "/srv/m", src = "tmpfs", fstype = "tmpfs"`
		fails = `kind(system.mount, h, path = "/srv/m", src = "tmpfs", fstype = "tmpfs"`
	)
	for name, x := range map[string]struct {
		mount      []string // the answers of mount.sh
		expr, want string
		last       string // the last action of mount.sh
		file       string // what fstab gets
	}{
		"mounted": {[]string{linux + "kind=empty", "", linux + at + "rw" + tmpfs, ""}, call + `, options = ["size=1m"]).changed`, "[True]", "reload", "tmpfs /srv/m tmpfs size=1m 0 0\n"},
		"not in one step": {[]string{linux + "kind=empty", "", linux + at + "rw" + tmpfs, "", linux + at + "ro" + tmpfs, ""},
			call + `, options = ["ro"]).changed`, "[True]", "reload", "tmpfs /srv/m tmpfs ro 0 0\n"},
		"not at all":     {[]string{linux + "kind=empty", "", linux + at + "rw" + tmpfs, "", linux + at + "rw" + tmpfs, ""}, fails + `, options = ["ro"])`, `["unsupported"]`, "unmount", ""},
		"gone at once":   {[]string{linux + "kind=empty", "", linux, ""}, fails + `)`, `["error"]`, "unmount", ""},
		"it stays":       {[]string{linux + "kind=empty", "", linux, "fail=error"}, fails + `)`, `["error"]`, "unmount", ""},
		"refused":        {[]string{linux + "kind=empty", "fail=error", ""}, fails + `)`, `["error"]`, "unmount", ""},
		"by hand before": {[]string{linux + "same=1 " + at + "rw" + tmpfs, linux + at + "rw" + tmpfs, "", linux + at + "rw" + tmpfs, ""}, call + `, options = ["size=1m"]).changed`, "[True]", "reload", "tmpfs /srv/m tmpfs size=1m 0 0\n"},
		"for the start":  {[]string{linux + "same=1 " + at + "rw" + tmpfs, ""}, call + `, options = ["defaults", "nofail"]).changed`, "[True]", "reload", "tmpfs /srv/m tmpfs defaults,nofail 0 0\n"},
		"another":        {[]string{linux + at + "rw" + tmpfs}, fails + `)`, `["precondition"]`, "look", ""},
		"full":           {[]string{linux + "kind=full"}, fails + `)`, `["precondition"]`, "look", ""},
		"a link":         {[]string{linux + "kind=other"}, fails + `)`, `["precondition"]`, "look", ""},
		"not root":       {[]string{"os=Linux uid=7 user=ann kind=empty"}, fails + `)`, `["permission"]`, "look", ""},
		"BSD": {[]string{"os=OpenBSD uid=0 kind=empty mount=/dev/sd0a|on|/|type|ffs|(local)", "", "os=OpenBSD uid=0 mount=tmpfs|on|/srv/m|type|tmpfs|(local,|nodev)", ""},
			call + `, options = ["nodev"]).changed`, "[True]", "reload", "tmpfs /srv/m tmpfs rw,nodev 0 0\n"},
		"BSD, a blank": {[]string{"os=FreeBSD uid=0"}, `kind(system.mount, h, path = "/srv/a b", src = "x", fstype = "ufs")`, `["unsupported"]`, "look", ""},
		"configured":   {[]string{linux + "kind=empty", ""}, call + `, state = "configured").changed`, "[True]", "reload", "tmpfs /srv/m tmpfs defaults 0 0\n"},
		"unmounted":    {[]string{linux + at + "rw" + tmpfs, ""}, `system.mount(h, path = "/srv/m", state = "unmounted").changed`, "[True]", "unmount", ""},
		"absent":       {[]string{linux + "kind=empty"}, `system.mount(h, path = "/srv/m", state = "absent").changed`, "[False]", "look", ""},
	} {
		got, c := b.calls(map[string][]string{"mount": x.mount}, x.expr)
		if got != x.want || c.args["mount"][0] != x.last || c.stdin["file_write"] != x.file {
			t.Errorf("%s: %s, last %q, fstab %q", name, got, c.args["mount"], c.stdin["file_write"])
		}
	}
	_, c := b.calls(map[string][]string{"mount": {linux + "kind=empty"}, "file_write": {"fail=concurrent_modification"}}, `kind(system.mount, h, path = "/srv/m", src = "x", fstype = "ext4", state = "configured", options = ["nofail"])`)
	if want := []string{"verify", "/srv/m", "x /srv/m ext4 nofail 0 0", "1"}; !slices.Equal(c.args["mount"], want) {
		t.Errorf("%q", c.args["mount"])
	}
}

func TestSysctlPlans(t *testing.T) {
	b := newBench(t)
	const (
		root  = "path=/etc/sysctl.d/90-sidera.conf uid=0 user=root "
		call  = `system.sysctl(h, values = {"vm.a": "4 5"}`
		fails = `kind(system.sysctl, h, values = {"vm.a": "4 5"}`
	)
	for name, x := range map[string]struct {
		sysctl     []string
		expr, want string
		args       string // the last of sysctl.sh
		file       string
	}{
		"set":              {[]string{root + "now=vm/a;set;1|1", ""}, call + `).out.path`, `["/etc/sysctl.d/90-sidera.conf"]`, "set 90-sidera.conf vm/a 4 5", "vm.a = 4 5\n"},
		"set already":      {[]string{root + "now=vm/a;set;4\t5"}, call + `).changed`, "[True]", "look 90-sidera.conf vm/a", "vm.a = 4 5\n"},
		"no directory":     {[]string{root + "directory=missing now=vm/a;fixed;4|5", ""}, call + `).changed`, "[True]", "directory 90-sidera.conf", "vm.a = 4 5\n"},
		"the file only":    {[]string{root}, call + `, live = False, file = "10-x.conf").changed`, "[True]", "look 10-x.conf", "vm.a = 4 5\n"},
		"not there":        {[]string{root + "now=vm/a;absent;", "fail=precondition"}, fails + `)`, `["precondition"]`, "set 90-sidera.conf vm/a 4 5", ""},
		"a container":      {[]string{root + "now=vm/a;fixed;1"}, fails + `)`, `["unsupported"]`, "look 90-sidera.conf vm/a", ""},
		"cannot be read":   {[]string{root + "now=vm/a;hidden;"}, fails + `)`, `["unsupported"]`, "look 90-sidera.conf vm/a", ""},
		"not root":         {[]string{"path=/etc/sysctl.conf uid=7 user=ann now=vm/a;fixed;1"}, fails + `)`, `["permission"]`, "look 90-sidera.conf vm/a", ""},
		"a later file":     {[]string{root + "file=/etc/sysctl.d/99-x.conf;vm.a=1 now=vm/a;set;4|5 other=x now=vm/b;set;1"}, fails + `)`, `["precondition"]`, "look 90-sidera.conf vm/a", ""},
		"absent, no file":  {[]string{root}, `system.sysctl(h, absent = ["vm.a"]).changed`, "[False]", "look 90-sidera.conf", ""},
		"no such argument": {nil, `kind(system.sysctl, h, values = {"../x": "1"})`, `["invalid_argument"]`, "", ""},
	} {
		got, c := b.calls(map[string][]string{"sysctl": x.sysctl}, x.expr)
		if got != x.want || strings.Join(c.args["sysctl"], " ") != x.args || c.stdin["file_write"] != x.file {
			t.Errorf("%s: %s, last %q, file %q", name, got, c.args["sysctl"], c.stdin["file_write"])
		}
	}
}

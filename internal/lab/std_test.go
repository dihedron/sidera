//go:build lab

package lab

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dihedron/sidera/internal/fleet"
	"github.com/dihedron/sidera/internal/lang"
	"github.com/dihedron/sidera/internal/plugin"
	"github.com/dihedron/sidera/internal/secret"
	"github.com/dihedron/sidera/internal/std"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
	"github.com/dihedron/sidera/pkg/sdk"
	"github.com/dihedron/sidera/pkg/sdk/sdktest"
)

// TestStd runs every idempotent operation that changes a host twice on each
// family, in containers with an init system: the first run must change
// something, the second nothing (plan M8).
func TestStd(t *testing.T) {
	f := newFixture(t, docker(t, "network", "inspect", "bridge", "-f", "{{(index .IPAM.Config 0).Gateway}}"))
	for family := range families {
		t.Run(family, func(t *testing.T) {
			t.Parallel()
			target, in := booted(t, family)
			f.suite(t, family, target, in)
		})
	}
}

// TestMounts is what system.mount and system.sysctl do in containers like those
// of TestStd. The kernel is that of this machine, so no parameter changes.
func TestMounts(t *testing.T) {
	f := &fixture{root: t.TempDir(), std: std.Plugin(std.Env{Version: "1.0.0", Root: t.TempDir(), RunDir: t.TempDir()})}
	for family := range families {
		t.Run(family, func(t *testing.T) {
			t.Parallel()
			target, in := booted(t, family)
			mounts(t, f, family, target, in)
			parameters(t, f, target, in)
		})
	}
}

// booted starts a container with an init system.
func booted(t *testing.T, family string) (sdktest.Target, func(string) string) {
	t.Helper()
	image := "sidera-lab-init-" + family
	docker(t, "build", "-q", "-t", image, "-f", "testdata/init-"+family+".Dockerfile", "testdata")
	id := docker(t, "run", "-d", "--label", "sidera-lab", "--cgroupns=private", "--cap-add", "SYS_ADMIN",
		"--security-opt", "apparmor=unconfined", "--tmpfs", "/run", "--tmpfs", "/run/lock", image)
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", id).Run() })
	in := func(script string) string { return docker(t, "exec", id, "sh", "-c", script) }
	if family != "alpine" {
		in("umount /etc/hostname") // docker's; hostnamed replaces the file
		in("for i in $(seq 60); do case $(systemctl is-system-running) in running|degraded) exit 0;; esac; sleep 0.5; done; exit 1")
	}
	return sdktest.Shell{Argv: []string{"docker", "exec", "-i", id}}, in
}

// TestAbsentRace removes a directory of an account that keeps putting links to a
// directory of root in it: what root has there must survive.
func TestAbsentRace(t *testing.T) {
	race := buildRace(t)
	p := std.Plugin(std.Env{Version: "1.0.0", Root: t.TempDir(), RunDir: t.TempDir()})
	for family := range families {
		t.Run(family, func(t *testing.T) {
			image := "sidera-lab-init-" + family
			docker(t, "build", "-q", "-t", image, "-f", "testdata/init-"+family+".Dockerfile", "testdata")
			id := docker(t, "run", "-d", "--rm", "--label", "sidera-lab", "--entrypoint", "sleep", image, "600")
			defer func() { _ = exec.Command("docker", "rm", "-f", id).Run() }()
			in := func(script string) string { return docker(t, "exec", id, "sh", "-c", script) }
			docker(t, "cp", race, id+":/race")
			in("chmod 755 /race; mkdir /victim; i=0; while [ $i -lt 200 ]; do : >/victim/$i; i=$((i+1)); done")
			for round := range 10 {
				in("mkdir /theirs /links && chown nobody /theirs /links")
				docker(t, "exec", "-d", "-u", "nobody", id, "sh", "-c", "/race /theirs /links /victim >/links/out 2>&1")
				in("for i in $(seq 100); do grep -q ready /links/out && exit 0; sleep 0.1; done; cat /links/out; exit 1")
				_, err := evaluate(t, p, sdktest.Shell{Argv: []string{"docker", "exec", "-i", id}}, t.TempDir(), `file.absent(h, path = "/theirs", recurse = True)`)
				if left := in("ls /victim | wc -l"); left != "200" {
					t.Fatalf("round %d: %s of 200 files left, %v", round, left, err)
				}
				if err != nil && family == "alpine" { // GNU rm gives up instead
					t.Fatalf("round %d: %v", round, err)
				}
				in("pkill race; rm -rf /theirs /links")
			}
		})
	}
}

// TestAttrsRace is the same race against the modes and owners of a tree: what
// root has elsewhere keeps its own. The container is thrown away, so that the
// paths that recurse must refuse are tried here only.
func TestAttrsRace(t *testing.T) {
	race := buildRace(t)
	p := std.Plugin(std.Env{Version: "1.0.0", Root: t.TempDir(), RunDir: t.TempDir()})
	for family := range families {
		t.Run(family, func(t *testing.T) {
			image := "sidera-lab-init-" + family
			docker(t, "build", "-q", "-t", image, "-f", "testdata/init-"+family+".Dockerfile", "testdata")
			id := docker(t, "run", "-d", "--rm", "--label", "sidera-lab", "--entrypoint", "sleep", image, "600")
			defer func() { _ = exec.Command("docker", "rm", "-f", id).Run() }()
			in := func(script string) string { return docker(t, "exec", id, "sh", "-c", script) }
			run := func(args string) error {
				_, err := evaluate(t, p, sdktest.Shell{Argv: []string{"docker", "exec", "-i", id}}, t.TempDir(), `file.attrs(h, recurse = True, `+args+`)`)
				return err
			}
			docker(t, "cp", race, id+":/race")
			in("chmod 755 /race; mkdir -m 755 /victim /srv/r; i=0; while [ $i -lt 200 ]; do : >/victim/$i; i=$((i+1)); done; chmod 600 /victim/*")
			for round := range 5 {
				in("mkdir /srv/r/theirs /srv/r/links && chown nobody /srv/r/theirs /srv/r/links")
				docker(t, "exec", "-d", "-u", "nobody", id, "sh", "-c", "/race /srv/r/theirs /srv/r/links /victim >/srv/r/links/out 2>&1")
				in("for i in $(seq 100); do grep -q ready /srv/r/links/out && exit 0; sleep 0.1; done; cat /srv/r/links/out; exit 1")
				err := run(`path = "/srv/r/theirs", owner = "nobody", mode = "0666", dir_mode = "0777"`)
				if got := in("stat -c '%U %a' /victim /victim/* | sort | uniq -c | xargs"); got != "200 root 600 1 root 755" {
					t.Fatalf("round %d: %s, %v", round, got, err)
				}
				if err != nil {
					t.Fatalf("round %d: %v", round, err)
				}
				in("pkill race; rm -rf /srv/r/theirs /srv/r/links")
			}

			before := in("stat -c '%n %U %a' / /etc /etc/* /usr/* | cksum")
			in("ln -s / /srv/root")
			for _, path := range []string{"/", "/etc", "/etc/", "/srv/../etc/.", "/srv/root/etc"} {
				if err := run(`path = "` + path + `", mode = "0600"`); err == nil || !strings.Contains(err.Error(), "neither the root directory nor one directly below it") {
					t.Errorf("%s: %v", path, err)
				}
			}
			if after := in("stat -c '%n %U %a' / /etc /etc/* /usr/* | cksum"); after != before {
				t.Error("something changed in a directory that recurse refuses")
			}

			// a second name of a file of root, in the tree of somebody else
			in("mkdir -m 2775 -p /srv/r/own/sub && ln /victim/1 /srv/r/own/sub/shadow && chown -h nobody /srv/r/own /srv/r/own/sub && chmod 2775 /srv/r/own")
			if err := run(`path = "/srv/r/own", owner = "nobody", mode = "0666"`); err == nil || !strings.Contains(err.Error(), "/srv/r/own/sub/shadow has another name") {
				t.Errorf("a hard link: %v", err)
			}
			if got := in("stat -c '%U %a' /victim/1 /srv/r/own | xargs"); got != "root 600 nobody 2775" {
				t.Errorf("after a hard link: %s", got)
			}
			if left := in("ls -A /tmp"); left != "" {
				t.Errorf("left in /tmp: %s", left)
			}
		})
	}
}

func buildRace(t *testing.T) string {
	t.Helper()
	race := filepath.Join(t.TempDir(), "race")
	build := exec.Command("go", "build", "-o", race, "./testdata/race")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return race
}

// The same race, in the home of a user that BusyBox removes; and the homes
// that stay, as they are not the user's own.
func TestHomeRemoval(t *testing.T) {
	race := buildRace(t)
	p := std.Plugin(std.Env{Version: "1.0.0", Root: t.TempDir(), RunDir: t.TempDir()})
	docker(t, "build", "-q", "-t", "sidera-lab-init-alpine", "-f", "testdata/init-alpine.Dockerfile", "testdata")
	id := docker(t, "run", "-d", "--rm", "--label", "sidera-lab", "--entrypoint", "sleep", "sidera-lab-init-alpine", "600")
	defer func() { _ = exec.Command("docker", "rm", "-f", id).Run() }()
	in := func(script string) string { return docker(t, "exec", id, "sh", "-c", script) }
	remove := func(name string) error {
		_, err := evaluate(t, p, sdktest.Shell{Argv: []string{"docker", "exec", "-i", id}}, t.TempDir(), `user.user(h, name = "`+name+`", state = "absent", remove_home = True)`)
		return err
	}
	if in("command -v userdel || echo none") != "none" {
		t.Fatal("the image has userdel: this tests deluser")
	}
	docker(t, "cp", race, id+":/race")
	in("chmod 755 /race; mkdir /victim; i=0; while [ $i -lt 200 ]; do : >/victim/$i; i=$((i+1)); done")
	for round := range 10 {
		in("adduser -D mallory && mkdir /home/mallory/tree /links && chown mallory /home/mallory/tree /links")
		docker(t, "exec", "-d", "-u", "mallory", id, "sh", "-c", "/race /home/mallory/tree /links /victim >/links/out 2>&1")
		in("for i in $(seq 100); do grep -q ready /links/out && exit 0; sleep 0.1; done; cat /links/out; exit 1")
		err := remove("mallory")
		if left := in("ls /victim | wc -l"); left != "200" {
			t.Fatalf("round %d: %s of 200 files left, %v", round, left, err)
		}
		if err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		if in("test ! -e /home/mallory && ! getent passwd mallory && echo gone") != "gone" {
			t.Fatalf("round %d: the user or the home is still there", round)
		}
		in("pkill race; rm -rf /links")
	}

	in("mkdir -p /srv/shared /data && touch /srv/shared/x /data/x")
	for name, home := range map[string]string{"top": "/data", "theirs": "/srv/shared", "slash": "/data/", "none": "/srv/none"} {
		in("adduser -D -H -h " + home + " " + name)
		if err := remove(name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if in("getent passwd "+name+" >/dev/null || echo gone") != "gone" {
			t.Errorf("%s is still there", name)
		}
	}
	if got := in("ls /data/x /srv/shared/x | wc -l"); got != "2" {
		t.Errorf("a home that is not the user's own was removed")
	}
}

// fixture is what the suite needs on the controller.
type fixture struct {
	root, url string // the project, and a server of "data" that the targets reach
	std       *sdk.Plugin
}

func newFixture(t *testing.T, gateway string) *fixture {
	t.Helper()
	root := t.TempDir()
	// OpenBSD and NetBSD do not know the other kind
	if err := os.WriteFile(filepath.Join(root, "bcrypt"), []byte("$2b$08$abcdefghijklmnopqrstuuEuTnUqlzh2Urjs2SrsUWfM7R.QA10.u" /* gitleaks:allow: of a password of the lab */), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "hash"), []byte("$6$salt$wH1sEYaaTZzdlsNu96.j6lPYpR.WZDu/F09FSlQdhN7G27dLwMDF1RN7jL5Pt28Kz6AV0dFazhJalggqCSQrD." /* gitleaks:allow: of a password of the lab */), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.MkdirAll(filepath.Join(root, "tree", "a b", "c"), 0o700), os.WriteFile(filepath.Join(root, "tree", "f"), []byte("one"), 0o600),
		os.WriteFile(filepath.Join(root, "tree", "a b", "run"), []byte("#!/bin/sh"), 0o700)); err != nil { //nolint:gosec // it is a program
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(root, "a.tar.gz"))
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	_ = tw.WriteHeader(&tar.Header{Name: "app-1.0/bin/app", Mode: 0o755, Size: 2})
	_, _ = io.WriteString(tw, "hi")
	_, _, _ = tw.Close(), gz.Close(), f.Close()

	lis, err := net.Listen("tcp", gateway+":0")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "data") }))
	_ = srv.Listener.Close()
	srv.Listener = lis
	srv.Start()
	t.Cleanup(srv.Close) // after the parallel subtests
	return &fixture{root: root, url: srv.URL, std: std.Plugin(std.Env{Version: "1.0.0", Root: root, RunDir: t.TempDir()})}
}

// labKey is a public key, whose private one nobody has.
const labKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIKqLbvQkZuS1EDFrdUPm7ZWnfTAlkAyOwXAc6CI0eGWz"

// TestRefused is what root refuses, in containers that are thrown away: trees
// where another account could lead it elsewhere, directories of the system, and
// links in the home of a user.
func TestRefused(t *testing.T) {
	p := std.Plugin(std.Env{Version: "1.0.0", Root: t.TempDir(), RunDir: t.TempDir()})
	for family := range families {
		t.Run(family, func(t *testing.T) {
			t.Parallel()
			image := "sidera-lab-init-" + family
			docker(t, "build", "-q", "-t", image, "-f", "testdata/init-"+family+".Dockerfile", "testdata")
			id := docker(t, "run", "-d", "--rm", "--label", "sidera-lab", "--entrypoint", "sleep", image, "600")
			defer func() { _ = exec.Command("docker", "rm", "-f", id).Run() }()
			in := func(script string) string { return docker(t, "exec", id, "sh", "-c", script) }
			root := t.TempDir()
			if err := errors.Join(os.Mkdir(filepath.Join(root, "sub"), 0o700), os.WriteFile(filepath.Join(root, "sub", "f"), []byte("x"), 0o600), os.WriteFile(filepath.Join(root, "f"), []byte("x"), 0o600)); err != nil {
				t.Fatal(err)
			}
			in(`mkdir /srv/ok /srv/theirs /srv/below /srv/below/sub /srv/open /srv/people /srv/up /srv/up/uploads /srv/led
				chown nobody /srv/theirs /srv/below/sub /srv/up/uploads; chmod 777 /srv/open; chgrp 1000 /srv/people; chmod 775 /srv/people
				ln -s /etc /srv/led/sub; ln -s /etc /srv/etc
				mkdir -p /home/eve/.ssh /home/mal /victim; echo secret >/victim/authorized_keys; chmod 600 /victim/authorized_keys
				echo eve:x:3001:3001::/home/eve:/bin/sh >>/etc/passwd; echo mal:x:3002:3002::/home/mal:/bin/sh >>/etc/passwd; echo lost:x:3003:3003::/home/lost:/bin/sh >>/etc/passwd
				ln -s /victim/authorized_keys /home/eve/.ssh/authorized_keys; ln -s /victim /home/mal/.ssh; chown -R -h 3001 /home/eve; chown -h 3002 /home/mal /home/mal/.ssh`)
			state := "find / -xdev -path /proc -prune -o -path /tmp -prune -o -exec stat -c '%n %u %g %a %Y %s' {} + | sort"
			before := in(state)
			for args, want := range map[string]string{
				`dest = "/srv/theirs"`:                                "untrusted directory /srv/theirs",
				`dest = "/srv/below"`:                                 "untrusted directory /srv/below/sub",
				`dest = "/srv/open"`:                                  "untrusted directory",
				`dest = "/srv/people"`:                                "untrusted directory",
				`dest = "/srv/theirs/new"`:                            "untrusted directory",
				`dest = "/srv/led"`:                                   "is a symbolic link, and something else in the project",
				`dest = "/srv/up", delete = True`:                     "untrusted directory /srv/up/uploads",
				`dest = "/srv/ok", owner = "nobody"`:                  "make /srv/ok with file.directory",
				`dest = "/srv/ok", dir_mode = "0777"`:                 "would let other accounts change",
				`dest = "/srv/ok", dir_mode = "0775", group = "1000"`: "would let other accounts change",
				`dest = "/", delete = True`:                           "delete works neither in the root directory nor in one directly below it",
				`dest = "/etc", delete = True`:                        "delete works neither",
				`dest = "/srv/../etc/.", delete = True`:               "delete works neither",
			} {
				if _, err := evaluate(t, p, sdktest.Shell{Argv: []string{"docker", "exec", "-i", id}}, root, `file.tree(h, src = "`+root+`", `+args+`)`); err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("%s: %v", args, err)
				}
			}
			for user, want := range map[string]string{"eve": "authorized_keys is a symbolic link", "mal": ".ssh is a symbolic link", "lost": "/home/lost is not there", "nobody-here": "there is no user"} {
				_, err := evaluate(t, p, sdktest.Shell{Argv: []string{"docker", "exec", "-i", id}}, root, `user.authorized_keys(h, user = "`+user+`", keys = ["`+labKey+`"])`)
				if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "secret") {
					t.Errorf("%s: %v", user, err)
				}
			}
			if after := in(state); after != before {
				t.Errorf("something changed:\n%s", strings.Join(slices.DeleteFunc(strings.Split(after, "\n"), func(l string) bool { return strings.Contains(before, l) }), "\n"))
			}
			// what is not of the project, and not touched, may belong to anybody
			if _, err := evaluate(t, p, sdktest.Shell{Argv: []string{"docker", "exec", "-i", id}}, root, `file.tree(h, src = "`+root+`", dest = "/srv/up")`); err != nil {
				t.Error(err)
			}
			if left := in("ls -A /tmp"); left != "" {
				t.Errorf("left in /tmp: %s", left)
			}
		})
	}
}

// suite runs the operations on one machine; in runs a script there as root, and
// fails the test if the script does.
func (f *fixture) suite(t *testing.T, family string, target sdktest.Target, in func(string) string) {
	t.Helper()
	const sum = "3a6eb0790f39ac87c94f3856b2dd2c5d110e6811602261a9a923d3bb23adc8b7" // of "data"
	in("mkdir /w")
	in("mkdir /w/shared && touch /w/shared/item && chmod 600 /w/shared/item && chown nobody /w/shared && ln -s /w/shared /w/alias")
	in("mkdir -m 775 /w/people /w/daemon && chgrp 1000 /w/people && chgrp 1 /w/daemon && ln -s daemon /w/link && ln -s /w/daemon /w/shared/link && chown -h nobody /w/shared/link")
	in("mkdir -m 1777 /w/sticky && touch /w/sticky/theirs /w/sticky/ours && mkdir /w/sticky/dir && chown nobody /w/sticky/theirs /w/sticky/dir")
	for _, expr := range []string{
		`file.attrs(h, path = "/w/shared/item", mode = "0644")`,
		`file.content(h, path = "/w/alias/new", data = "hello")`,
		`file.copy(h, src = "hash", dest = "/w/shared/copy")`,
		`file.unpack(h, src = "a.tar.gz", dest = "/w/shared", creates = "/w/shared/bin/app", strip = 1)`,
		`file.content(h, path = "/w/shared/link/new", data = "hello")`,
		`file.content(h, path = "/w/people/new", data = "hello")`,
		`file.content(h, path = "/w/sticky/new", data = "hello", owner = "nobody")`,
		`file.content(h, path = "/w/sticky/dir/new", data = "hello")`,
		`file.content(h, path = "/w/sticky/../sticky/dir/new", data = "hello")`,
		`file.attrs(h, path = "/w/sticky/theirs", mode = "0600")`,
		`file.directory(h, path = "/w/sticky/a/b", parents = True)`,
		`file.link(h, path = "/w/shared/new", target = "/etc")`,
		`file.link(h, path = "/w/shared/item", target = "/etc", force = True)`,
		`file.link(h, path = "/w/sticky/dir/new", target = "/etc")`,
		`file.absent(h, path = "/w/shared/item")`,
		`file.absent(h, path = "/w/alias/item", recurse = True)`,
		`file.absent(h, path = "/w/shared/link")`,
		`file.unpack(h, src = "a.tar.gz", dest = "/w/sticky", creates = "/w/sticky/bin/app", strip = 1)`,
	} {
		if _, err := evaluate(t, f.std, target, f.root, expr); err == nil || !strings.Contains(err.Error(), "untrusted directory") {
			t.Errorf("%s: expected untrusted directory, got %v", expr, err)
		}
	}
	if in(`[ "$(stat -c %a /w/shared/item)" = 600 ] && [ "$(ls -A /w/shared | xargs)" = "item link" ] && [ "$(ls -A /w/sticky | sort | xargs)" = "dir ours theirs" ] && [ -z "$(ls -A /w/people /w/daemon /w/sticky/dir | grep -v :)" ] && echo ok`) != "ok" {
		t.Error("unexpected change in shared directory")
	}
	rsync, hash, kept := "rsync", "hash", `'ann:$6$salt$' /etc/shadow`
	switch family {
	case "freebsd":
		kept = `'ann:$6$salt$' /etc/master.passwd`
	case "openbsd":
		rsync = "rsync--" // the plain one of its flavours
		hash, kept = "bcrypt", `'ann:$2b$08$' /etc/master.passwd`
	case "netbsd":
		hash, kept = "bcrypt", `'ann:$2b$08$' /etc/master.passwd`
	}
	// some images have them
	if _, err := evaluate(t, f.std, target, f.root, `pkg.package(h, names = ["`+rsync+`", "jq"], state = "absent")`); err != nil {
		t.Error(err)
	}
	for _, c := range []struct {
		call  string
		check string // prints "ok" when the change is there
	}{
		{`file.content(h, path = "/w/a", data = "one\ntwo\n", owner = "nobody", mode = "0640")`, `[ "$(stat -c '%U %a' /w/a)" = "nobody 640" ] && echo ok`},
		{`file.content(h, path = "/w/sticky/new", data = "hello")`, `[ "$(cat /w/sticky/new)" = hello ] && echo ok`},
		{`file.copy(h, src = "hash", dest = "/w/sticky/copy")`, `[ -s /w/sticky/copy ] && echo ok`},
		{`file.attrs(h, path = "/w/sticky/ours", mode = "0600")`, `[ "$(stat -c %a /w/sticky/ours)" = 600 ] && echo ok`},
		{`file.directory(h, path = "/w/sticky/made", mode = "0700")`, `[ "$(stat -c %a /w/sticky/made)" = 700 ] && echo ok`},
		{`file.link(h, path = "/w/sticky/l", target = "/etc")`, `[ "$(readlink /w/sticky/l)" = /etc ] && echo ok`},
		{`file.link(h, path = "/w/sticky/l", target = "/usr")`, `[ "$(readlink /w/sticky/l)" = /usr ] && [ ! -e /etc/usr ] && echo ok`},
		{`file.absent(h, path = "/w/sticky/theirs")`, `[ ! -e /w/sticky/theirs ] && echo ok`},
		{`file.absent(h, path = "/w/sticky/dir", recurse = True)`, `[ ! -e /w/sticky/dir ] && echo ok`},
		{`file.content(h, path = "/w/link/../link/new", data = "hello")`, `[ "$(cat /w/daemon/new)" = hello ] && echo ok`},
		{`file.copy(h, src = "hash", dest = "/w/b")`, `[ -s /w/b ] && echo ok`},
		{`file.directory(h, path = "/w/d/e", parents = True, mode = "0750")`, `[ "$(stat -c %a /w/d/e)" = 750 ] && echo ok`},
		{`file.attrs(h, path = "/w/d", mode = "4755", owner = "nobody")`, `[ "$(stat -c '%U %a' /w/d)" = "nobody 4755" ] && echo ok`},
		{`file.attrs(h, path = "/w/d", mode = "0640", dir_mode = "2750", owner = "nobody", group = "1", recurse = True)`, `[ "$(stat -c '%U %g %a' /w/d/e)" = "nobody 1 2750" ] && echo ok`},
		{`file.attrs(h, path = "/w/d", dir_mode = "0711", recurse = True)`, `[ "$(stat -c '%U %a' /w/d/e)" = "nobody 711" ] && echo ok`},
		{`file.tree(h, src = "tree", dest = "/w/tree", group = "1")`, `[ "$(stat -c '%U %g %a' /w/tree/f)" = "root 1 644" ] && [ "$(stat -c '%g %a' "/w/tree/a b/run" "/w/tree/a b/c" | xargs)" = "1 755 1 755" ] && echo ok`},
		{`file.tree(h, src = "tree", dest = "/w/tree", mode = "0640", dir_mode = "2750")`, `[ "$(stat -c '%U %g %a' "/w/tree/a b/run")" = "root 1 640" ] && [ "$(stat -c %a /w/tree "/w/tree/a b/c" | xargs)" = "2750 2750" ] && echo ok`},
		{`file.tree(h, src = "tree", dest = "/w/tree", delete = True)`,
			`[ "$(cat /w/tree/f) $(stat -c '%g %a' /w/tree/f)" = "one 1 604" ] && [ "$(ls -A /w/tree | xargs)" = "a b f" ] && [ -e /etc/passwd ] && echo ok`},
		{`file.absent(h, path = "/w/tree", recurse = True)`, `[ ! -e /w/tree ] && echo ok`},
		{`file.link(h, path = "/w/l", target = "d")`, `[ -L /w/l ] && echo ok`},
		{`file.absent(h, path = "/w/l")`, `[ ! -L /w/l ] && echo ok`},
		{`file.absent(h, path = "/w/d", recurse = True)`, `[ ! -e /w/d ] && echo ok`},
		{`file.line(h, path = "/w/a", line = "2", match = "^two")`, `[ "$(tail -n 1 /w/a)" = 2 ] && echo ok`},
		{`file.block(h, path = "/w/a", block = "x\ny")`, `[ "$(wc -l </w/a)" -eq 6 ] && echo ok`},
		{`file.content(h, path = "/w/v", data = "true\n", validate = ["sh", "-n", "{}"])`, `[ "$(cat /w/v)" = true ] && echo ok`},
		{`file.replace(h, path = "/w/a", regex = "^one$", repl = "1")`, `[ "$(stat -c '%U %a' /w/a)$(head -n 1 /w/a)" = "nobody 6401" ] && echo ok`},
		{`file.fetch(h, path = "/w/a", dest = "` + family + `")`, `echo ok`},
		{`file.unpack(h, src = "a.tar.gz", dest = "/w/opt", creates = "/w/opt/bin/app", strip = 1)`, `[ "$(/bin/cat /w/opt/bin/app)" = hi ] && echo ok`},
		{`file.download(h, url = "` + f.url + `", dest = "/w/c", sha256 = "` + sum + `")`, `[ "$(cat /w/c)" = data ] && echo ok`},
		{`file.download(h, url = "` + f.url + `", dest = "/w/t", sha256 = "` + sum + `", via = "target")`, `[ "$(cat /w/t)" = data ] && echo ok`},

		{`user.group(h, name = "ops", gid = 4000)`, `grep -q '^ops:[^:]*:4000:' /etc/group && echo ok`},
		{`user.group(h, name = "extra")`, `grep -q '^extra:' /etc/group && echo ok`},
		{`user.user(h, name = "ann", uid = 4001, group = "ops", groups = ["extra"], shell = "/bin/sh", comment = "Ann B", home = "/home/ann2")`,
			`[ "$(id -u ann) $(id -gn ann)" = "4001 ops" ] && id -nG ann | grep -q extra && [ -d /home/ann2 ] && echo ok`},
		{`user.user(h, name = "ann", comment = "")`, `grep -q '^ann:[^:]*:4001:4000::' /etc/passwd && echo ok`},
		{`user.user(h, name = "ann", groups = [])`, `id -nG ann | grep -q extra || echo ok`},
		{`user.user(h, name = "ann", groups = ["extra"], append = True)`, `id -nG ann | grep -q extra && echo ok`},
		{`user.user(h, name = "ann", password_hash = secret("file:` + f.root + `/` + hash + `"))`, `grep -qF ` + kept + ` && echo ok`},
		{`user.user(h, name = "kim", shell = "/sbin/nologin", home = "/home/kim")`,
			// "!" would lock the keys out too, as the sshd of Alpine has no PAM
			`[ -d /home/kim ] && { [ ! -e /etc/alpine-release ] || grep -q '^kim:[*]:' /etc/shadow; } && echo ok`},
		{`user.authorized_keys(h, user = "kim", keys = ["` + labKey + ` one"])`, `[ "$(stat -c '%U %a' /home/kim/.ssh /home/kim/.ssh/authorized_keys | xargs)" = "kim 700 kim 600" ] && grep -q ' one$' /home/kim/.ssh/authorized_keys && echo ok`},
		{`user.authorized_keys(h, user = "kim", keys = ["no-pty ` + labKey + `"])`,
			`[ "$(stat -c %a /home/kim/.ssh /home/kim/.ssh/authorized_keys | xargs)" = "700 600" ] && [ "$(cut -c 1-18 /home/kim/.ssh/authorized_keys | xargs)" = "no-pty ssh-ed25519 # mine" ] && echo ok`},
		{`user.authorized_keys(h, user = "kim", keys = ["` + labKey + `"], state = "absent")`, `[ "$(cat /home/kim/.ssh/authorized_keys)" = "# mine" ] && [ "$(ls -A /home/kim/.ssh)" = authorized_keys ] && echo ok`},
		{`user.user(h, name = "kim", state = "absent", remove_home = True)`, `[ -e /home/kim ] || echo ok`},
		{`user.user(h, name = "svc", system = True, create_home = False)`, `[ "$(id -u svc)" -lt 1000 ] && [ ! -e /home/svc ] && echo ok`},
		{`user.user(h, name = "ann", state = "absent", remove_home = True)`, `grep -q '^ann:' /etc/passwd || [ -e /home/ann2 ] || echo ok`},
		{`user.group(h, name = "extra", state = "absent")`, `grep -q '^extra:' /etc/group || echo ok`},

		{`pkg.package(h, name = "` + rsync + `")`, `command -v rsync >/dev/null && echo ok`},
		{`pkg.package(h, name = "` + rsync + `", state = "absent")`, `command -v rsync >/dev/null || echo ok`},
		{`pkg.package(h, name = "` + rsync + `", state = "latest", update_cache = True)`, `command -v rsync >/dev/null && echo ok`},
		{`pkg.package(h, names = ["` + rsync + `", "jq"])`, `command -v rsync >/dev/null && command -v jq >/dev/null && echo ok`},
		{`pkg.package(h, names = ["` + rsync + `", "jq"], state = "absent")`, `command -v rsync || command -v jq || echo ok`},
		{`pkg.package(h, names = ["jq", "` + rsync + `"], state = "latest")`, `command -v rsync >/dev/null && command -v jq >/dev/null && echo ok`},

		{`service.service(h, name = "veiled", masked = True, state = "stopped")`,
			`[ "$(systemctl is-enabled veiled)" = masked ] && ! systemctl is-active -q veiled && [ ! -e /etc/systemd/system/multi-user.target.wants/veiled.service ] && echo ok`},
		{`service.service(h, name = "veiled", masked = False, state = "started", enabled = True)`, `systemctl is-enabled -q veiled && systemctl is-active -q veiled && echo ok`},
		{`service.service(h, name = "sr-nowhere", masked = True)`, `[ "$(readlink /etc/systemd/system/sr-nowhere.service)" = /dev/null ] && echo ok`},
		{`service.service(h, name = "sr-nowhere", masked = False)`, `[ ! -L /etc/systemd/system/sr-nowhere.service ] && echo ok`},
		{`service.service(h, name = "lab", state = "started", enabled = True)`, `pgrep -f 'sleep (infinity|99999[9])' >/dev/null && echo ok`},
		{`service.service(h, name = "packaged", daemon_reload = True)`, `systemctl show -p FragmentPath packaged | grep -q =/etc/ && echo ok`},
		{`service.service(h, name = "lab", daemon_reload = True)`, `echo ok`},
		{`service.service(h, name = "lab", state = "stopped")`, `pgrep -f 'sleep (infinity|99999[9])' >/dev/null || echo ok`},
		{`service.service(h, name = "lab", enabled = False)`, `echo ok`},
		{`system.hostname(h, name = "lab-` + family + `.example.com")`, `[ "$(uname -n)" = lab-` + family + `.example.com ] && echo ok`},
	} {
		t.Run(strings.SplitN(c.call, "(", 2)[0], func(t *testing.T) {
			if family == "netbsd" && strings.Contains(c.call, `name = "ann", groups = [`) {
				// it cannot take a user out of a group, and says so
				_, err := evaluate(t, f.std, target, f.root, `user.user(h, name = "ann", groups = [])`)
				if err == nil || !strings.Contains(err.Error(), "NetBSD has no tool that removes a user from a group") {
					t.Errorf("%v", err)
				}
				return
			}
			if family == "alpine" && strings.Contains(c.call, `comment = ""`) {
				t.Skip("it needs the package shadow")
			}
			if other := family == "alpine" || strings.HasSuffix(family, "bsd"); strings.Contains(c.call, "masked = ") {
				if other {
					_, err := evaluate(t, f.std, target, f.root, `service.service(h, name = "lab", masked = True)`)
					if err == nil || !strings.Contains(err.Error(), "masked is for systemd") {
						t.Errorf("%v", err)
					}
					sdktest.Idempotent(t, f.std, target, `service.service(h, name = "lab", state = "started", masked = False)`)
					sdktest.Idempotent(t, f.std, target, `service.service(h, name = "lab", state = "stopped")`)
					return
				}
				in(testFile("veiled-unit.sh"))
			} else if strings.Contains(c.call, "daemon_reload") {
				if other {
					t.Skip("for systemd")
				}
				// systemd has loaded a package's unit when one of the same name
				// comes in /etc: it does not say that it needs a reload
				in(testFile("packaged-unit.sh"))
				in("echo '# new' >>/etc/systemd/system/lab.service")
			}
			switch { // what somebody else did to it before
			case strings.Contains(c.call, "delete = True"):
				in(`cd /w/tree && echo x >f && chmod 604 f && mkdir -p old/er && touch 'old/a b' && ln -s /etc old/l`)
			case strings.Contains(c.call, "no-pty"):
				in(`cd /home/kim/.ssh && chmod 755 . && echo '# mine' >>authorized_keys && chmod 644 authorized_keys`)
			}
			sdktest.Idempotent(t, f.std, target, c.call)
			if got := in(c.check + "; true"); got != "ok" {
				t.Errorf("%s: not there: %q", c.call, got)
			}
		})
	}
	judged(t, f, target, in)
	in("rm -rf /w")
	if left := in("ls -A /tmp | grep '^[.]sr[.]' || true"); left != "" {
		t.Errorf("left behind: %s", left)
	}
	t.Log(gathered(t, f.std, target, f.root))
	if strings.HasSuffix(family, "bsd") {
		onBSD(t, f, target, in)
	}
	if family == "alpine" {
		unchanged(t, f, target, in)
	}
}

// mounts goes through the states of a mount, and what is refused. The kind of
// file system is one that needs no disk.
func mounts(t *testing.T, f *fixture, family string, target sdktest.Target, in func(string) string) {
	t.Helper()
	kind, src := "tmpfs", "tmpfs"
	if family == "openbsd" { // it has no tmpfs in its kernel
		kind, src = "mfs", "swap"
	}
	linux := !strings.HasSuffix(family, "bsd")
	in("mkdir -p /w; [ -e /etc/fstab ] || : >/etc/fstab; cp /etc/fstab /w/fstab; mkdir -p /srv/m /srv/full /srv/real; touch /srv/full/x; ln -s /srv/real /srv/link; chown nobody /srv/real")
	call := func(at, more string) string {
		return `system.mount(h, path = "/srv/` + at + `", src = "` + src + `", fstype = "` + kind + `"` + more + `)`
	}
	size := `"size=1m"`
	switch family { // whose own fstab has it so
	case "openbsd":
		size = `"-s=4m"`
	case "netbsd":
		size = `"-s1m"`
	}
	is := func(step, script string) {
		t.Helper()
		if got := in("{ " + script + "; } >/dev/null && echo ok; true"); got != "ok" {
			t.Errorf("%s: not so: %s", step, in("mount | grep /srv; cat /etc/fstab"))
		}
	}
	const on = "mount | grep 'on /srv/m '"
	for _, step := range []struct{ what, call, check string }{
		{"mounted", call("m", `, options = ["nosuid", `+size+`]`), on + " | grep nosuid && grep ' /srv/m ' /etc/fstab"},
		{"other options", call("m", `, options = ["nosuid", "noexec", `+size+`]`), on + " | grep nosuid | grep noexec"},
		{"one less", call("m", `, options = ["noexec", `+size+`]`), on + " | grep noexec && ! " + on + " | grep nosuid"},
		{"for the start only", call("m", `, options = ["noexec", "noauto", `+size+`]`), on + " | grep noexec && grep noauto /etc/fstab"},
		{"unmounted", `system.mount(h, path = "/srv/m", state = "unmounted")`, "! " + on + " && grep ' /srv/m ' /etc/fstab"},
		{"mounted again", call("m", `, options = ["noexec", "noauto", `+size+`]`), on},
		{"absent", `system.mount(h, path = "/srv/m", state = "absent")`, "! " + on + " && [ \"$(cat /etc/fstab)\" = \"$(cat /w/fstab)\" ]"},
		{"configured", call("m", `, options = ["noauto", `+size+`], state = "configured"`), "! " + on + " && grep ' /srv/m ' /etc/fstab"},
		{"absent, not mounted", `system.mount(h, path = "/srv/m", state = "absent")`, "[ \"$(cat /etc/fstab)\" = \"$(cat /w/fstab)\" ]"},
		{"covered", call("full", `, cover = True, options = [`+size+`]`), "[ ! -e /srv/full/x ]"},
		{"uncovered", `system.mount(h, path = "/srv/full", state = "absent")`, "[ -e /srv/full/x ] && [ \"$(cat /etc/fstab)\" = \"$(cat /w/fstab)\" ]"},
	} {
		sdktest.Idempotent(t, f.std, target, step.call)
		is(step.what, step.check)
	}
	// what somebody else changed is put right, although the line is as it must be
	if linux {
		sdktest.Idempotent(t, f.std, target, call("m", `, options = ["nosuid"]`))
		in("mount -o remount,suid -t tmpfs tmpfs /srv/m")
		sdktest.Idempotent(t, f.std, target, call("m", `, options = ["nosuid"]`))
		is("put right", on+" | grep nosuid")
		in("umount /srv/m; mkdir /srv/m/.x; rmdir /srv/m/.x; cp /w/fstab /etc/fstab")
		bind := `system.mount(h, path = "/srv/m", src = "/srv/full", fstype = "none", options = ["bind", "ro"])`
		sdktest.Idempotent(t, f.std, target, bind)
		is("bound", "[ -e /srv/m/x ] && ! touch /srv/m/y 2>/dev/null")
	} else {
		sdktest.Idempotent(t, f.std, target, call("m", `, options = [`+size+`]`))
	}
	before := in("cat /etc/fstab; mount")
	for expr, want := range map[string]string{
		`system.mount(h, path = "/srv/m", src = "/dev/other", fstype = "ext4")`: "unmount it first",
		call("full", ""):  "is not empty",
		call("link", ""):  "through a symbolic link",
		call("nodir", ""): "file.directory makes it",
		`system.mount(h, path = "/srv/nodir2", src = "x", fstype = "ext4", state = "configured")`: "file.directory makes it",
		`system.mount(h, path = "/srv/real", src = "/dev/nothing", fstype = "ext4")`:              "cannot mount /dev/nothing",
	} {
		if _, err := evaluate(t, f.std, target, f.root, expr); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", expr, err)
		}
	}
	if linux && in("findmnt --help 2>/dev/null | grep -c verify || true") == "1" {
		verify := `system.mount(h, path = "/srv/real", src = "UUID=0b1c8a52-6f0e-4d53-9a53-0d4f7c1e2a11", fstype = "ext4", state = "configured"`
		if _, err := evaluate(t, f.std, target, f.root, verify+`)`); err == nil || !strings.Contains(err.Error(), "does not work now") {
			t.Errorf("a line that does not work: %v", err)
		}
	}
	if after := in("cat /etc/fstab; mount"); after != before {
		t.Errorf("a refusal changed something:\n%s\n---\n%s", before, after)
	}
	in("umount /srv/m; cp /w/fstab /etc/fstab; rm -rf /srv/m /srv/full /srv/real /srv/link /w")
}

// parameters sets one of the kernel, unless this is a container, where the file
// is all that changes.
func parameters(t *testing.T, f *fixture, target sdktest.Target, in func(string) string) {
	t.Helper()
	name, other := "vm.swappiness", "net/ipv4/ip_default_ttl"
	if in("uname -s") != "Linux" {
		name, other = "kern.maxfiles", "kern.maxproc"
	}
	file := in("[ -d /etc/sysctl.d ] || [ -d /run/systemd/system ] && echo /etc/sysctl.d/90-sidera.conf || echo /etc/sysctl.conf")
	now := func() string { return in("sysctl -n " + name + " 2>/dev/null || cat /proc/sys/vm/swappiness") }
	before := now()
	want := "1" + before // it is a number, and may grow
	if name == "vm.swappiness" {
		want = map[bool]string{true: "18", false: "17"}[before == "17"]
	}
	live := ""
	if in("[ -e /proc/sys/vm ] && ! (: >>/proc/sys/vm/swappiness) 2>/dev/null && echo ro || true") == "ro" {
		_, err := evaluate(t, f.std, target, f.root, `system.sysctl(h, values = {"`+name+`": "`+want+`"})`)
		if err == nil || !strings.Contains(err.Error(), "cannot be changed here") || in("ls "+file+" 2>/dev/null || true") != "" {
			t.Errorf("in a container: %v", err)
		}
		live = ", live = False"
	}
	sdktest.Idempotent(t, f.std, target, `system.sysctl(h, values = {"`+name+`": "`+want+`"}`+live+`)`)
	if got := in("grep '^" + name + " = " + want + "$' " + file + " || true"); got == "" {
		t.Errorf("not in the file: %s", in("cat "+file))
	}
	if live == "" {
		if got := now(); got != want {
			t.Errorf("%s is %s", name, got)
		}
		for expr, what := range map[string]string{
			`{"` + name + `": "many"}`: "", `{"vm.no_such_thing": "1"}`: "has no parameter vm.no_such_thing",
		} {
			if _, err := evaluate(t, f.std, target, f.root, `system.sysctl(h, values = `+expr+`)`); err == nil || !strings.Contains(err.Error(), what) {
				t.Errorf("%s: %v", expr, err)
			}
		}
		if got := in("grep -c -e many -e no_such " + file + " || true"); got != "0" {
			t.Errorf("a refused value is in the file: %s", in("cat "+file))
		}
	}
	if strings.Contains(file, "sysctl.d") {
		in("echo '" + name + "=3' >/etc/sysctl.d/99-other.conf")
		_, err := evaluate(t, f.std, target, f.root, `system.sysctl(h, values = {"`+name+`": "`+want+`"}`+live+`)`)
		if err == nil || !strings.Contains(err.Error(), "99-other.conf is read after "+file) {
			t.Errorf("a later file: %v", err)
		}
		in("rm /etc/sysctl.d/99-other.conf")
	}
	sdktest.Idempotent(t, f.std, target, `system.sysctl(h, absent = ["`+name+`"], values = {"`+other+`": "`+in("sysctl -n "+strings.ReplaceAll(other, "/", ".")+" 2>/dev/null || cat /proc/sys/"+other)+`"})`)
	if got := in("grep -c '" + name + "' " + file + " || true"); got != "0" {
		t.Errorf("still in the file: %s", in("cat "+file))
	}
}

// judged gives broken files to the programs that judge them on this host.
func judged(t *testing.T, f *fixture, target sdktest.Target, in func(string) string) {
	t.Helper()
	in("echo old >/w/judged")
	for tool, argv := range map[string]string{
		"sh":             `["sh", "-n", "{}"]`,
		"visudo":         `["visudo", "-cf", "{}"]`,
		"/usr/sbin/sshd": `["/usr/sbin/sshd", "-t", "-f", "{}"]`,
	} {
		if in("command -v "+tool+" || true") == "" {
			continue
		}
		_, err := evaluate(t, f.std, target, f.root, `file.content(h, path = "/w/judged", data = "if (\n", validate = `+argv+`)`)
		if err == nil || !strings.Contains(err.Error(), "refuses the new content") {
			t.Errorf("%s: %v", tool, err)
		}
	}
	if got := in("cat /w/judged; ls -A /w | grep '^.sr' || true"); got != "old" {
		t.Errorf("a refused file: %q", got)
	}
}

// onBSD checks what only the BSDs do otherwise.
func onBSD(t *testing.T, f *fixture, target sdktest.Target, in func(string) string) {
	t.Helper()
	openBSD := in("uname -s") == "OpenBSD"
	// the group users of OpenBSD is 10: there, not one of the system
	in("mkdir -m 775 /w10 && chgrp 10 /w10")
	_, err := evaluate(t, f.std, target, f.root, `file.content(h, path = "/w10/new", data = "x")`)
	if refused := err != nil && strings.Contains(err.Error(), "untrusted directory"); refused != openBSD {
		t.Errorf("a directory that group 10 can change: %v", err)
	}
	in("rm -rf /w10")
	if in("uname -s") != "FreeBSD" {
		in("useradd bea")
		before := in("grep ^bea: /etc/master.passwd")
		_, err := evaluate(t, f.std, target, f.root, `user.user(h, name = "bea", password_hash = secret("file:`+f.root+`/hash"))`)
		if err == nil || !strings.Contains(err.Error(), "does not know the kind of this password hash") {
			t.Errorf("a $6$ hash: %v", err)
		}
		if after := in("grep ^bea: /etc/master.passwd"); after != before {
			t.Error("the account was changed")
		}
	}
	raceBSD(t, f, target, in)
	if n := in("ls /etc/master.passwd* /etc/ptmp* 2>/dev/null | wc -l"); n != "1" {
		t.Errorf("%s files of passwords: vipw left one", n)
	}
}

// raceBSD is TestAttrsRace and TestAbsentRace on a machine: the user deploy, not nobody, whose
// shell is nologin.
func raceBSD(t *testing.T, f *fixture, target sdktest.Target, in func(string) string) {
	t.Helper()
	race := filepath.Join(t.TempDir(), "race")
	build := exec.Command("go", "build", "-o", race, "./testdata/race")
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOARCH=amd64", "GOOS="+strings.ToLower(in("uname -s")))
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	file, err := os.Open(race)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	if err := target.Put(t.Context(), nil, "", &pluginv1.PutHeader{Path: "/race", Mode: 0o755}, file); err != nil {
		t.Fatal(err)
	}
	in("mkdir /victim /races; i=0; while [ $i -lt 200 ]; do : >/victim/$i; i=$((i+1)); done")
	for round := range 10 {
		// others each time: the race may leave OpenBSD a directory with a wrong
		// count of links, which nothing but fsck removes
		theirs, links := fmt.Sprintf("/races/theirs%d", round), fmt.Sprintf("/races/links%d", round)
		in(`mkdir ` + theirs + ` ` + links + ` && chown deploy ` + theirs + ` ` + links + `
			su deploy -c "/race ` + theirs + ` ` + links + ` /victim >` + links + `/out 2>&1 </dev/null &" 3>&-
			for i in $(seq 100); do grep -q ready ` + links + `/out && exit 0; sleep 0.1; done; cat ` + links + `/out; exit 1`)
		before := in("ls -ln /victim | cksum")
		_, err := evaluate(t, f.std, target, f.root, `file.attrs(h, path = "`+theirs+`", recurse = True, owner = "deploy", mode = "0666", dir_mode = "0777")`)
		if err != nil && strings.Contains(err.Error(), "another account changed the tree meanwhile") {
			t.Logf("round %d: attrs: %v", round, err)
			err = nil
		}
		if after := in("ls -ln /victim | cksum"); err != nil || after != before {
			t.Fatalf("round %d: attrs: %v; the files of root were %s, are %s", round, err, before, after)
		}
		_, err = evaluate(t, f.std, target, f.root, `file.absent(h, path = "`+theirs+`", recurse = True)`)
		t.Logf("round %d: %v", round, err) // it may give up
		if left := in("ls /victim | wc -l | tr -d ' '"); left != "200" {
			t.Fatalf("round %d: %s of 200 files left, %v", round, left, err)
		}
		in("pkill race; rm -rf " + theirs + " " + links + " || true")
	}
	in("rm -rf /victim /race; rm -rf /races || true")
}

// unchanged asks BusyBox for what it cannot do: the operation says so before
// it makes the part that it could.
func unchanged(t *testing.T, f *fixture, target sdktest.Target, in func(string) string) {
	t.Helper()
	if in("command -v usermod || true") != "" {
		return // the image has the package shadow
	}
	in("adduser -D bea && addgroup more")
	before := in("cat /etc/passwd /etc/group")
	_, err := evaluate(t, f.std, target, f.root, `user.user(h, name = "bea", groups = ["more"], shell = "/bin/false")`)
	if err == nil || !strings.Contains(err.Error(), "changing the shell of user bea needs usermod, which is not installed: Alpine has it in the package shadow") {
		t.Errorf("%v", err)
	}
	_, err = evaluate(t, f.std, target, f.root, `user.user(h, name = "bea", groups = ["more", "none"])`)
	if err == nil || !strings.Contains(err.Error(), "there is no group none") {
		t.Errorf("%v", err)
	}
	if after := in("cat /etc/passwd /etc/group"); after != before {
		t.Errorf("left half done: %s", after)
	}
}

// gathered runs what only looks, or always changes something.
func gathered(t *testing.T, p *sdk.Plugin, target sdktest.Target, root string) string {
	t.Helper()
	v, err := evaluate(t, p, target, root, "look(h)")
	if err != nil {
		t.Error(err)
	}
	return v
}

// evaluate gives the value of an expression on the host h.
func evaluate(t *testing.T, p *sdk.Plugin, target sdktest.Target, root, expr string) (string, error) {
	t.Helper()
	dir := t.TempDir()
	src := strings.Replace(testFile("evaluate.star"), "EXPR", expr, 1)
	file := filepath.Join(dir, "main.star")
	if err := os.WriteFile(file, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	set, err := plugin.Embed(t.Context(), p, plugin.Options{Transport: target, Root: root})
	if err != nil {
		t.Fatal(err)
	}
	defer set.Close()
	l, err := lang.NewLoader(lang.LoaderOptions{Root: dir, Ops: set.Ops})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	prog, err := lang.Load(l, file, "")
	if err != nil {
		t.Fatal(err)
	}
	inv, err := fleet.NewBuilder().Build()
	if err != nil {
		t.Fatal(err)
	}
	v, err := prog.Run(t.Context(), lang.RunOptions{Fleet: inv, Now: time.Now(), Resolve: secret.Resolver{Root: root}.Resolve})
	if err != nil {
		return "", err
	}
	return v.String(), nil
}

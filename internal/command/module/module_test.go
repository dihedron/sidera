package module

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dihedron/sidera/internal/command/course"
	"github.com/dihedron/sidera/internal/module"
)

const repo = "example.com/o/lib"

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgSign=false", "-c", "tag.gpgSign=false"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, src := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestModules goes from module lock to course test and preflight, offline,
// on a project that loads a module from a local repository.
func TestModules(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	lib := t.TempDir()
	git(t, lib, "init", "-q", "-b", "main")
	write(t, lib, map[string]string{
		"greet/greet.star":      testFile("greet.star"),
		"greet/words.star":      "word = \"hello\"\n",
		"greet/files/tail.txt":  "from the module",
		"greet/greet_test.star": "def test_not_in_the_project(ctx):\n    assert.eq(1, 2)\n",
	})
	git(t, lib, "add", "-A")
	git(t, lib, "commit", "-q", "-m", "c")
	git(t, lib, "tag", "v1")

	root := t.TempDir()
	write(t, root, map[string]string{
		"sidera.lock":          `{"version":1,"plugins":[]}`,
		"greet/files/tail.txt": "from the project",
		"greet/words.star":     "word = \"bye\"\n",
		"main.star":            "load(\"@git//" + repo + ":greet/greet.star@v1\", \"greet\")\n\nREQUIRES = requires(sidera = \"[0.1.0,)\")\n\ndef main(ctx):\n    return greet(\"web1\")\n",
		"main_test.star":       "load(\"@git//" + repo + ":greet/greet.star@v1\", \"greet\")\n\ndef test_greet(ctx):\n    assert.eq(greet(\"web1\"), \"hello web1, from the module\")\n",
	})
	t.Chdir(root)
	hook = func(s *module.Store) {
		g := s.Fetcher.(*module.Git)
		g.URLs, g.AllowFile = map[string]string{repo: "file:///" + strings.TrimPrefix(filepath.ToSlash(lib), "/")}, true
	}
	t.Cleanup(func() { hook = func(*module.Store) {} })
	var out bytes.Buffer
	Stdout, Stderr, course.Stdout = &out, &out, &out
	t.Cleanup(func() { Stdout, Stderr, course.Stdout = os.Stdout, os.Stderr, os.Stdout })
	run := func(c interface{ Execute([]string) error }) (string, error) {
		out.Reset()
		err := c.Execute(nil)
		return out.String(), err
	}

	pre := &course.Preflight{Modules: course.Modules{Offline: true}}
	pre.Args.Course = "main.star"
	if _, err := run(pre); err == nil || !strings.Contains(err.Error(), "not in sidera.lock: run sidera module lock") {
		t.Fatalf("preflight before the lock: %v", err)
	}
	if s, err := run(&Lock{}); err != nil || !strings.Contains(s, "pinned "+repo+" v1 ") {
		t.Fatalf("lock: %q %v", s, err)
	}
	show := &Show{Output: "plain", Offline: true}
	show.Args.Modules = []string{"@git//" + repo + ":greet/greet.star@v1"}
	if s, err := run(show); err != nil || !strings.Contains(s, "sidera    [0.1.0,)\n") || !strings.Contains(s, "required  curl\n") || !strings.Contains(s, "packages  p*\n") || !strings.Contains(s, "optional  -\n") {
		t.Fatalf("show: %q %v", s, err)
	}
	if s, err := run(show); err != nil || !strings.Contains(s, "effects   ") {
		t.Fatalf("show: no effects in %q %v", s, err)
	}
	if s, err := run(show); err != nil || !strings.Contains(s, "\nParameters:\n  size (int) = 3: how many\n") || !strings.Contains(s, "\nConstants:\n  LOUD: ") ||
		!strings.Contains(s, "\ngreet(who)\n    Greets somebody.\n\n    Args:\n      who (string): their name.\n") || !strings.Contains(s, "\n\n    only reads on controller (local.read)\n") {
		t.Fatalf("show: no documentation in %q %v", s, err)
	}
	show.Output = "json"
	if s, err := run(show); err != nil || !strings.Contains(s, `"sidera": "[0.1.0,)"`) || !strings.Contains(s, `"required": [`) || !strings.Contains(s, `"optional": []`) || !strings.Contains(s, `"signature": "greet(who)"`) {
		t.Fatalf("show json: %q %v", s, err)
	}
	show.Output, show.Args.Modules = "plain", []string{"main.star"}
	if s, err := run(show); err != nil || !strings.Contains(s, "required  -\n") {
		t.Fatalf("show of a module without TOOLS: %q %v", s, err)
	}
	// a plugin that is not installed: its operations are unknown, with a warning
	lone := t.TempDir()
	for name, text := range map[string]string{
		"sidera.lock": `{"plugins":[{"name":"gone","version":"1.0.0","platforms":{}}]}`,
		"m.star":      "load(\"@op//gone\", \"gone\")\ndef f():\n    gone.thing()\n",
	} {
		if err := os.WriteFile(filepath.Join(lone, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	show.Args.Modules = []string{filepath.Join(lone, "m.star")}
	if s, err := run(show); err != nil || !strings.Contains(s, "unknown (gone.thing)") {
		t.Fatalf("show without the plugin: %q %v", s, err)
	}
	for _, args := range [][]string{{"no-such.star"}, {"main.star", "main.star"}, {"@git//x"}} {
		show.Args.Modules = args
		if _, err := run(show); err == nil {
			t.Fatalf("show %v: no error", args)
		}
	}
	strict := &Show{Output: "plain", Offline: true, Strict: true}
	strict.Args.Modules = []string{"@git//" + repo + ":greet/greet.star@v1"}
	if s, err := run(strict); err != nil || s != "documentation complete: 1 module(s)\n" {
		t.Fatalf("strict: %q %v", s, err)
	}
	strict.Args.Modules = append(strict.Args.Modules, "main.star")
	if s, err := run(strict); err == nil || !strings.HasPrefix(s, "main.star:1: the module has no docstring\nmain.star:5: main has no docstring\n") {
		t.Fatalf("strict on a module without documentation: %q %v", s, err)
	}
	for _, args := range [][]string{{"no-such.star"}, {"/"}} {
		strict.Args.Modules = args
		if _, err := run(strict); err == nil {
			t.Fatalf("strict %v: no error", args)
		}
	}
	strict.Output = "json"
	if _, err := run(strict); err == nil {
		t.Fatal("strict with JSON: no error")
	}
	if s, err := run(&List{}); err != nil || !strings.Contains(s, repo+"  v1   ") || !strings.HasSuffix(s, "cached\n") {
		t.Fatalf("list: %q %v", s, err)
	}
	if s, err := run(&Lock{Update: true, Prune: true}); err != nil || strings.Contains(s, "pinned") {
		t.Fatalf("update and prune with nothing to change: %q %v", s, err)
	}
	if err := os.RemoveAll(lib); err != nil { // the network is off from here
		t.Fatal(err)
	}
	if s, err := run(&course.Test{Modules: course.Modules{Offline: true}, Timeout: "1m"}); err != nil || !strings.Contains(s, "1 tests, 0 failed") {
		t.Fatalf("course test: %q %v", s, err)
	}
	if s, err := run(pre); err != nil || !strings.Contains(s, "@git//"+repo+":greet/words.star@v1") {
		t.Fatalf("preflight: %q %v", s, err)
	}
	stale := filepath.Join(root, "vendor/modules", repo+"@"+strings.Repeat("0", 40))
	if err := os.MkdirAll(stale, 0o755); err != nil {
		t.Fatal(err)
	}
	if s, err := run(&Vendor{Prune: true}); err != nil || !strings.HasSuffix(s, "removed vendor/modules/"+repo+"@"+strings.Repeat("0", 40)+"\n") {
		t.Fatalf("vendor --prune: %q %v", s, err)
	}
	if s, err := run(&Vendor{}); err != nil || !strings.HasPrefix(s, "vendored "+repo+" v1 in vendor/modules/"+repo+"@") {
		t.Fatalf("vendor: %q %v", s, err)
	}
	if err := os.RemoveAll(filepath.Join(root, ".sidera")); err != nil {
		t.Fatal(err)
	}
	if s, err := run(&course.Test{Modules: course.Modules{Offline: true}, Timeout: "1m"}); err != nil || !strings.Contains(s, "1 tests, 0 failed") {
		t.Fatalf("course test with vendored modules: %q %v", s, err)
	}
	if s, err := run(&List{}); err != nil || !strings.HasSuffix(s, "vendored\n") {
		t.Fatalf("list: %q %v", s, err)
	}
	if _, err := run(pre); err != nil {
		t.Fatalf("preflight on the vendored copy: %v", err)
	}
	// One changed byte stops the run before it starts.
	dirs, _ := filepath.Glob(filepath.Join(root, "vendor/modules", repo+"@*"))
	words := filepath.Join(dirs[0], "greet/words.star")
	_ = os.Chmod(words, 0o644)
	_ = os.WriteFile(words, []byte("word = \"hola\"\n"), 0o444)
	if _, err := run(pre); err == nil || !strings.Contains(err.Error(), "the files do not match sidera.lock") {
		t.Fatalf("changed copy: %v", err)
	}
	if s, _ := run(&List{}); !strings.HasSuffix(s, "mismatch\n") {
		t.Errorf("list: %q", s)
	}
	bad := &Lock{}
	bad.Args.Repos = []string{repo}
	if _, err := run(bad); err == nil {
		t.Error("repositories without --update")
	}
}

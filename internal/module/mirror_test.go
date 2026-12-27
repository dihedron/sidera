package module

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// As the repository of a project would be: Git is told that its address is
// that of a directory.
func TestMirror(t *testing.T) {
	r := newRepo(t)
	const address = "https://git.example/ops.git"
	settings := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(settings, []byte("[url \""+r.url()+"\"]\n\tinsteadOf = "+address+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", settings)
	g, dir, ctx := &Git{AllowFile: true}, filepath.Join(t.TempDir(), "mirror"), t.Context()
	first := r.commit(map[string]string{"main.star": "a = 1\n", ".gitattributes": "*.star -diff\n"})
	tip := func(want string) {
		t.Helper()
		if got, err := g.Mirror(ctx, address, "main", dir); err != nil || got != want {
			t.Fatalf("%s, want %s: %v", got, want, err)
		}
	}
	tip(first)
	c, err := g.Describe(ctx, dir, first)
	if err != nil || c.Author != "t" || c.Email != "t@example.invalid" || c.Subject != "c" || c.At.IsZero() {
		t.Errorf("%+v: %v", c, err)
	}
	// the branch is rewritten: the old commit is still there
	r.git("checkout", "-q", "--orphan", "other")
	second := r.commit(map[string]string{"main.star": "a = 2\n"})
	r.git("branch", "-M", "other", "main")
	tip(second)

	diff, whole, err := g.Diff(ctx, dir, first, second, 10000)
	if err != nil || !whole || !strings.Contains(diff, "-a = 1\n+a = 2") || !strings.Contains(diff, "1 file changed") {
		t.Errorf("%v %v\n%s", whole, err, diff)
	}
	if diff, whole, err = g.Diff(ctx, dir, "", second, 10000); err != nil || !whole || !strings.Contains(diff, "+a = 2") {
		t.Errorf("all of it: %v %v\n%s", whole, err, diff)
	}
	if diff, whole, err = g.Diff(ctx, dir, "", second, 20); err != nil || whole || len(diff) != 20 {
		t.Errorf("a part: %d bytes, %v %v", len(diff), whole, err)
	}

	for _, d := range []string{dir, filepath.Join(t.TempDir(), "new")} { // and a machine that never saw it
		if err := g.Obtain(ctx, address, first, d); err != nil {
			t.Fatal(err)
		}
		dest := t.TempDir()
		if err := g.Export(ctx, d, first, dest); err != nil {
			t.Fatal(err)
		}
		if b, err := os.ReadFile(filepath.Join(dest, "main.star")); err != nil || string(b) != "a = 1\n" {
			t.Errorf("%q: %v", b, err)
		}
	}
}

func TestMirrorRefusals(t *testing.T) {
	g, dir, ctx := &Git{Binary: "/nonexistent/git"}, t.TempDir(), t.Context()
	const url, no = "https://git.example/ops.git", "--output=/tmp/x"
	commit := strings.Repeat("a", 40)
	mirror := func(url, branch string) error { _, err := g.Mirror(ctx, url, branch, dir); return err }
	_, notCommit := g.Describe(ctx, dir, no)
	_, _, notFrom := g.Diff(ctx, dir, no, commit, 1)
	_, _, notTo := g.Diff(ctx, dir, commit, no, 1)
	for name, err := range map[string]error{
		"a file":      mirror("file:///srv/ops", "main"),
		"a password":  mirror("https://u:p@x/y", "main"),
		"an option":   mirror(no, "main"),
		"a branch":    mirror(url, no),
		"obtain":      g.Obtain(ctx, url, no, dir),
		"obtain from": g.Obtain(ctx, no, commit, dir),
		"describe":    notCommit,
		"from":        notFrom,
		"to":          notTo,
		"export":      g.Export(ctx, dir, no, dir),
	} {
		if err == nil || !strings.Contains(err.Error(), "invalid") && !strings.Contains(err.Error(), "password") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := mirror(url, "main"); err == nil {
		t.Error("ran a missing git")
	}
}

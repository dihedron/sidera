package worker

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dihedron/sidera/internal/module"
	"github.com/dihedron/sidera/internal/serve/store"
)

const address = "https://git.example/ops.git"

// repository makes w.dir a Git repository, which Git finds at address, and
// ties the voyage of w to a project of it.
func (w *world) repository() (project int64) {
	w.t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		w.t.Skip("no git")
	}
	settings := filepath.Join(w.t.TempDir(), "gitconfig")
	w.do(os.WriteFile(settings, []byte("[user]\n\tname = t\n\temail = t@example.invalid\n[url \"file:///"+strings.TrimPrefix(filepath.ToSlash(w.dir), "/")+"\"]\n\tinsteadOf = "+address+"\n"), 0o600))
	w.t.Setenv("GIT_CONFIG_GLOBAL", settings)
	w.git("init", "-q", "-b", "main")
	w.o.Git, w.o.Dir = &module.Git{AllowFile: true}, w.t.TempDir()
	ctx := w.t.Context()
	project, err := w.s.AddGitProject(ctx, w.account, w.admin, "git", address, "main")
	w.do(err)
	// its fleet is a file of the project too
	fleet, err := w.s.AddProjectFleet(ctx, w.account, w.admin, "git", project, "fleet.json")
	w.do(err)
	old, err := w.s.VoyageOf(ctx, w.account, w.admin, w.voyage)
	w.do(err)
	w.voyage, err = w.s.AddVoyage(ctx, w.account, w.admin, store.Voyage{Name: "git", Project: project, File: "main.star", Fleet: fleet, Params: old.Params})
	w.do(err)
	return project
}

func (w *world) git(args ...string) string {
	w.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = w.dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		w.t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (w *world) commit(files map[string]string) string {
	w.t.Helper()
	for name, text := range files {
		w.do(os.WriteFile(filepath.Join(w.dir, name), []byte(text), 0o600))
	}
	w.git("add", "-A")
	w.git("commit", "-q", "-m", "a change")
	return w.git("rev-parse", "HEAD")
}

// looked waits until a worker has looked, and gives the newest commit.
func (w *world) looked(project int64) (store.Project, *store.Revision) {
	w.t.Helper()
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		p, err := w.s.ProjectOf(w.t.Context(), w.account, w.admin, project)
		w.do(err)
		if !p.Waits() {
			r, err := w.s.Revisions(w.t.Context(), w.account, w.admin, project, 1)
			w.do(err)
			if len(r) == 0 {
				return p, nil
			}
			return p, &r[0]
		}
		if time.Now().After(end) {
			w.t.Fatal("nobody looks at the project")
		}
	}
}

func TestProjectFromGit(t *testing.T) {
	w := newWorld(t)
	close(w.two)
	project := w.repository()
	first := w.commit(map[string]string{"fleet.json": `{"hosts": [{"name": "a", "address": "192.0.2.1"}]}`})
	w.work()
	ctx := t.Context()
	p, r := w.looked(project)
	if p.Error != "" || r == nil || r.Commit != first || r.Problems != "" || !r.Whole || !strings.Contains(r.Changes, "+def main(ctx):") || r.Author != "t <t@example.invalid>" {
		t.Fatalf("%+v\n%+v", p, r)
	}
	if _, err := w.s.Course(ctx, w.account, w.admin, w.voyage); err == nil || !strings.Contains(err.Error(), "approved") {
		t.Errorf("a course before the approval: %v", err)
	}
	w.do(w.s.Approve(ctx, w.account, w.admin, project, first, ""))
	if _, err := w.s.Course(ctx, w.account, w.admin, w.voyage); err != nil {
		t.Error(err)
	}
	if got := w.until(w.ask(store.Apply, nil), store.Succeeded); got.Commit != first || got.FleetCommit != first {
		t.Errorf("%+v", got)
	}

	// a course that does not load is told of, and runs go on with the first
	broken := w.commit(map[string]string{"main.star": "def main(ctx):\n    return 1\n"})
	w.do(w.s.Look(ctx, w.account, w.admin, project))
	if _, r = w.looked(project); r.Commit != broken || r.Base != first || !strings.Contains(r.Problems, "main.star, main: ") || !strings.Contains(r.Problems, "REQUIRES") || !strings.Contains(r.Changes, "+    return 1") {
		t.Errorf("%+v", r)
	}
	w.until(w.ask(store.Apply, nil), store.Succeeded)

	// a repository that is gone does not stop what is approved
	w.do(os.Rename(filepath.Join(w.dir, ".git"), filepath.Join(w.dir, "git")))
	w.do(w.s.Look(ctx, w.account, w.admin, project))
	if p, _ = w.looked(project); p.Error == "" || p.Approved != first {
		t.Errorf("%+v", p)
	}
	w.until(w.ask(store.Apply, nil), store.Succeeded)
	w.do(os.Rename(filepath.Join(w.dir, "git"), filepath.Join(w.dir, ".git")))

	// without its settings file it is no project
	w.git("rm", "-q", "sidera.yaml")
	bare := w.commit(nil)
	w.do(w.s.Look(ctx, w.account, w.admin, project))
	if _, r = w.looked(project); r.Commit != bare || !strings.Contains(r.Problems, "no sidera.yaml") {
		t.Errorf("%+v", r)
	}
}

// A run that was interrupted goes on with its commit, whatever is approved
// since, also where the files are not.
func TestResumeAtItsCommit(t *testing.T) {
	w := newWorld(t)
	project := w.repository()
	first := w.commit(map[string]string{"fleet.json": `{"hosts": [{"name": "a", "address": "192.0.2.1"}]}`})
	stop := w.work()
	ctx := t.Context()
	w.looked(project)
	w.do(w.s.Approve(ctx, w.account, w.admin, project, first, ""))
	id := w.ask(store.Apply, nil)
	w.reached()
	w.do(w.s.Cancel(ctx, w.account, w.admin, id))
	w.until(id, store.Interrupted)
	next := w.commit(map[string]string{"main.star": "def main(ctx):\n    return 1\n"})
	w.do(w.s.Look(ctx, w.account, w.admin, project))
	w.looked(project)
	w.do(w.s.Approve(ctx, w.account, w.admin, project, next, first))
	stop()

	w.o.Dir = t.TempDir()
	// first the repository cannot be reached: the run can still be resumed
	w.do(os.Rename(filepath.Join(w.dir, ".git"), filepath.Join(w.dir, "git")))
	stop = w.work()
	w.do(w.s.Resume(ctx, w.account, w.admin, id, true))
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		r, err := w.s.Run(ctx, w.account, w.admin, id)
		w.do(err)
		if r.State == store.Interrupted && strings.Contains(r.Message, "did not start") {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("%+v", r)
		}
	}
	w.do(os.Rename(filepath.Join(w.dir, "git"), filepath.Join(w.dir, ".git")))
	close(w.two)
	w.do(w.s.Resume(ctx, w.account, w.admin, id, true))
	if r := w.until(id, store.Succeeded); r.Commit != first {
		t.Errorf("%+v", r)
	}
	if n := w.counted("/one"); n != 1 {
		t.Errorf("/one was asked for %d times", n)
	}
	stop()

	// what no run needs is removed once it is old
	home := w.o.home(project)
	old := time.Now().Add(-2 * unused)
	for _, name := range []string{first, "new-1", "mine"} {
		w.do(os.MkdirAll(filepath.Join(home, name), 0o700))
		w.do(os.Chtimes(filepath.Join(home, name), old, old))
	}
	k, err := w.s.Worker(ctx)
	w.do(err)
	defer k.Close()
	w.do(w.o.sweep(ctx, k, project))
	entries, err := os.ReadDir(home)
	w.do(err)
	for _, e := range entries {
		if e.Name() == first || e.Name() == "new-1" {
			t.Errorf("%s stays", e.Name())
		}
	}
	if _, err := os.Stat(filepath.Join(home, "mine")); err != nil {
		t.Error("a file of somebody else is gone")
	}
}

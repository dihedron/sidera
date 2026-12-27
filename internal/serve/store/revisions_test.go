package store

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestRevisions(t *testing.T) {
	w := newWorld(t)
	ctx, s, k := t.Context(), w.s, w.worker(t)
	a, b, c := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	id := must[int64](t)
	const url = "https://git.example/ops.git"
	for name, err := range map[string]error{
		"a file":     second(s.AddGitProject(ctx, w.account, w.admin, "git", "file:///srv/ops", "main")),
		"a password": second(s.AddGitProject(ctx, w.account, w.admin, "git", "https://a:b@git.example/ops", "main")),
		"an option":  second(s.AddGitProject(ctx, w.account, w.admin, "git", url, "-x")),
		"no branch":  second(s.AddGitProject(ctx, w.account, w.admin, "git", url, "")),
	} {
		if err == nil {
			t.Errorf("%s is taken", name)
		}
	}
	want(t, "bob adds", second(s.AddGitProject(ctx, w.account, w.bob, "git", url, "main")), ErrDenied)
	project := id(s.AddGitProject(ctx, w.account, w.admin, "git", url, "main"))
	fleet := id(s.AddFleet(ctx, w.account, w.admin, "gitted"))
	voyage := id(s.AddVoyage(ctx, w.account, w.admin, Voyage{Name: "gitted", Project: project, File: "main.star", Fleet: fleet}))
	o := Object{Kind: OfProject, ID: project}
	get := func() Project {
		t.Helper()
		return must[Project](t)(s.ProjectOf(ctx, w.account, w.admin, project))
	}
	due := func() *Project {
		t.Helper()
		return must[*Project](t)(k.Due(ctx, w.account, time.Hour))
	}
	found := func(commit, base string) {
		t.Helper()
		p := get()
		if err := k.Found(ctx, w.account, &p, &Revision{Commit: commit, Author: "a\x00uthor", Subject: "s", MadeAt: time.Now(), Base: base, Changes: "changes of " + commit, Whole: true}); err != nil {
			t.Fatal(err)
		}
	}

	// it waits to be looked at, and so do requests that come meanwhile
	p := due()
	if p == nil || p.ID != project || !p.Waits() {
		t.Fatalf("%+v", p)
	}
	if err := s.Look(ctx, w.account, w.admin, project); err != nil {
		t.Fatal(err)
	}
	if err := k.NotFound(ctx, w.account, p, "no such host"); err != nil {
		t.Fatal(err)
	}
	if g := get(); !g.Waits() || g.Error != "no such host" || due() == nil {
		t.Errorf("the second request is lost: %+v", g)
	}
	found(a, "")
	if g := get(); g.Waits() || g.Error != "" || g.Approved != "" || due() != nil {
		t.Errorf("%+v", g)
	}
	if p, err := k.Due(ctx, w.account, 0); err != nil || p == nil {
		t.Errorf("nobody looks again: %v", err)
	}

	// nothing runs before an approval, which takes the right to
	ask := func() (*Run, error) {
		n, err := s.Ask(ctx, w.account, w.admin, voyage, Simulate, nil)
		if err != nil {
			return nil, err
		}
		return s.Run(ctx, w.account, w.admin, n)
	}
	if _, err := ask(); !errors.Is(err, errNoCommit) {
		t.Errorf("a run without a commit: %v", err)
	}
	want(t, "bob sees", second(s.Revisions(ctx, w.account, w.bob, project, 9)), ErrDenied)
	want(t, "bob reads", second(s.ProjectOf(ctx, w.account, w.bob, project)), ErrDenied)
	w.grant(t, Operator, o)
	want(t, "bob approves", s.Approve(ctx, w.account, w.bob, project, a, ""), ErrDenied)
	want(t, "bob looks", s.Look(ctx, w.account, w.bob, project), ErrDenied)
	w.grant(t, Approver, o)
	want(t, "bob does without", s.SetApproval(ctx, w.account, w.bob, project, false), ErrDenied)
	want(t, "a commit nobody found", s.Approve(ctx, w.account, w.bob, project, b, ""), ErrNotFound)
	want(t, "approve", s.Approve(ctx, w.account, w.bob, project, a, ""), nil)
	run := must[*Run](t)(ask())
	if run.Commit != a || run.FleetCommit != "" {
		t.Errorf("%+v", run)
	}

	// what was looked at against another commit is not approved
	found(b, a)
	found(c, a)
	want(t, "approve b", s.Approve(ctx, w.account, w.bob, project, b, a), nil)
	want(t, "approve c, seen against a", s.Approve(ctx, w.account, w.bob, project, c, a), ErrMoved)
	want(t, "approve c, never seen against b", s.Approve(ctx, w.account, w.bob, project, c, b), ErrNotFound)
	want(t, "go back", s.Approve(ctx, w.account, w.bob, project, a, b), nil)
	want(t, "and forth", s.Approve(ctx, w.account, w.bob, project, b, a), nil)
	found(c, a) // found while somebody approved b
	revisions := must[[]Revision](t)(s.Revisions(ctx, w.account, w.bob, project, 9))
	if len(revisions) != 3 || revisions[0].Commit != c || revisions[0].Changes != "" || revisions[0].Author != "a\uFFFDuthor" {
		t.Errorf("%+v", revisions)
	}
	found(c, b)
	if revisions = must[[]Revision](t)(s.Revisions(ctx, w.account, w.bob, project, 1)); len(revisions) != 1 || revisions[0].Changes != "changes of "+c {
		t.Errorf("%+v", revisions)
	}

	// a run keeps its commit, and a simulation is applied with its own
	j := must[*Job](t)(k.Take(ctx, w.account))
	if j == nil || j.ID != run.ID || j.Commit != a || j.URL != url || j.Directory != "" {
		t.Fatalf("%+v", j)
	}
	if needed := must[[]string](t)(k.Needed(ctx, w.account)); !slices.Contains(needed, a) || !slices.Contains(needed, b) || slices.Contains(needed, c) {
		t.Errorf("needed: %v", needed)
	}
	want(t, "apply what goes on", second(s.AskAgain(ctx, w.account, w.admin, run, nil)), ErrState)
	want(t, "finish", k.Finish(ctx, w.account, j.ID, Succeeded, "", 0, nil), nil)
	run = must[*Run](t)(s.Run(ctx, w.account, w.admin, run.ID))
	want(t, "apply what was simulated with a", second(s.AskAgain(ctx, w.account, w.admin, run, nil)), ErrMoved)
	want(t, "go back", s.Approve(ctx, w.account, w.bob, project, a, b), nil)
	want(t, "apply it now", second(s.AskAgain(ctx, w.account, w.admin, run, nil)), nil)

	// without approval, the newest is the one
	want(t, "without a person", s.SetApproval(ctx, w.account, w.admin, project, false), nil)
	found(c, a)
	if g := get(); g.Approved != c {
		t.Errorf("%+v", g)
	}
	entries := must[[]Entry](t)(s.Audit(ctx, w.account, w.admin, 0, 1))
	if entries[0].Action != "approve" || !strings.Contains(entries[0].Object, c) || entries[0].Actor != "no approval needed" {
		t.Errorf("%+v", entries[0])
	}
	want(t, "approve a directory", s.Approve(ctx, w.account, w.admin, w.project, a, ""), ErrNotFound)
	if courses := must[[]Question](t)(k.CoursesOf(ctx, w.account, project)); len(courses) != 1 || courses[0].File != "main.star" || courses[0].Entry != "main" {
		t.Errorf("%+v", courses)
	}
}

func second[T any](_ T, err error) error { return err }

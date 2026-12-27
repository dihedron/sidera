package worker

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dihedron/sidera/internal/config"
	"github.com/dihedron/sidera/internal/module"
	"github.com/dihedron/sidera/internal/serve/store"
)

const (
	every   = 5 * time.Minute // a look at the branch of each project
	changes = 256 << 10       // bytes of what changed that a page shows
	unused  = time.Hour       // how old files are that are removed
)

// look finds new commits of the projects from Git, until ctx ends.
func (o Options) look(ctx context.Context, w *store.Worker) {
	for ctx.Err() == nil {
		p, err := w.Due(ctx, o.Account, every)
		if err == nil && p != nil {
			var r *store.Revision
			if r, err = o.revision(ctx, w, p); err == nil {
				err = w.Found(ctx, o.Account, p, r)
			} else if ctx.Err() == nil {
				o.Log.Warn("no look at the commits of a project", "project", p.Name, "error", err)
				err = w.NotFound(ctx, o.Account, p, err.Error())
			}
			if err == nil {
				err = o.sweep(ctx, w, p.ID)
			}
		}
		if err != nil && ctx.Err() == nil {
			o.Log.Error("the commits of a project are not recorded", "error", err)
		}
		if err != nil || p == nil {
			select {
			case <-ctx.Done():
			case <-time.After(poll):
			}
		}
	}
}

// fetcher is the Git to fetch with: that of the options, which tests set, or
// a plain one.
func (o Options) fetcher() *module.Git {
	if o.Git != nil {
		return o.Git
	}
	return &module.Git{Log: o.Log}
}

// home has the mirror of a project and its files at some commits.
func (o Options) home(project int64) string {
	return filepath.Join(o.Dir, o.Account, strconv.FormatInt(project, 10))
}

func (o Options) mirror(project int64) string { return filepath.Join(o.home(project), "git") }

// revision is the newest commit of a project, or nil if that is the approved
// one.
func (o Options) revision(ctx context.Context, w *store.Worker, p *store.Project) (*store.Revision, error) {
	g, dir := o.fetcher(), o.mirror(p.ID)
	commit, err := g.Mirror(ctx, p.URL, p.Branch, dir)
	if err != nil || commit == p.Approved {
		return nil, err
	}
	c, err := g.Describe(ctx, dir, commit)
	if err != nil {
		return nil, err
	}
	r := &store.Revision{Commit: commit, Author: fmt.Sprintf("%s <%s>", c.Author, c.Email), Subject: c.Subject, MadeAt: c.At, Base: p.Approved}
	if p.Approved != "" {
		if err := g.Obtain(ctx, p.URL, p.Approved, dir); err != nil {
			return nil, err
		}
	}
	if r.Changes, r.Whole, err = g.Diff(ctx, dir, p.Approved, commit, changes); err != nil {
		return nil, err
	}
	r.Problems, err = o.problems(ctx, w, p, commit)
	return r, err
}

// problems loads the courses that voyages name. That runs nothing on a host; the
// plugins of the project start only to describe their operations.
func (o Options) problems(ctx context.Context, w *store.Worker, p *store.Project, commit string) (string, error) {
	if _, err := o.checkout(ctx, p.ID, p.URL, commit); err != nil {
		if ctx.Err() != nil {
			return "", err
		}
		return err.Error(), nil
	}
	courses, err := w.CoursesOf(ctx, o.Account, p.ID)
	if err != nil {
		return "", err
	}
	var out []string
	for _, q := range courses {
		q.URL, q.Commit = p.URL, commit
		if _, text := o.describe(ctx, &q); text != "" {
			out = append(out, fmt.Sprintf("%s, %s: %s", q.File, q.Entry, text))
		}
	}
	return strings.Join(out, "\n"), ctx.Err()
}

// checkouts gives a run the files of its projects from Git.
func (o Options) checkouts(ctx context.Context, j *store.Job) (err error) {
	if j.URL != "" {
		if j.Directory, err = o.checkout(ctx, j.Course.Project, j.URL, j.Commit); err != nil {
			return err
		}
	}
	if j.FleetURL != "" {
		j.FleetDir, err = o.checkout(ctx, *j.Fleet.Project, j.FleetURL, j.FleetCommit)
	}
	return err
}

// checkout is the directory with the files of a project at a commit, which it
// makes if it must.
func (o Options) checkout(ctx context.Context, project int64, url, commit string) (string, error) {
	dir := filepath.Join(o.home(project), commit)
	if _, err := os.Stat(dir); err == nil {
		return dir, nil
	}
	g := o.fetcher()
	if err := g.Obtain(ctx, url, commit, o.mirror(project)); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(o.home(project), "new-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	if err := g.Export(ctx, o.mirror(project), commit, tmp); err != nil {
		return "", err
	}
	// or the settings of a directory above it would be taken
	if _, err := os.Stat(filepath.Join(tmp, config.File)); err != nil {
		return "", fmt.Errorf("the repository has no %s at its root", config.File)
	}
	if err := os.Rename(tmp, dir); err != nil {
		if _, there := os.Stat(dir); there != nil {
			return "", err
		} // else somebody else has made it
	}
	return dir, nil
}

var checkoutName = regexp.MustCompile(`^([0-9a-f]{40}|new-[0-9]+)$`)

// sweep removes the files of commits that no run needs any more.
func (o Options) sweep(ctx context.Context, w *store.Worker, project int64) error {
	entries, err := os.ReadDir(o.home(project))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	needed, err := w.Needed(ctx, o.Account)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !checkoutName.MatchString(e.Name()) || slices.Contains(needed, e.Name()) {
			continue
		}
		if info, err := e.Info(); err != nil || time.Since(info.ModTime()) < unused {
			continue
		}
		if err := os.RemoveAll(filepath.Join(o.home(project), e.Name())); err != nil {
			return err
		}
	}
	return nil
}

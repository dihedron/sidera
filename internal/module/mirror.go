package module

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/dihedron/sidera/internal/lang"
)

// branchRef is where a mirror has the branch that it follows.
const branchRef = "refs/sidera/branch"

// Mirror brings the bare repository dir, which it makes, up to date with a
// branch of the repository at url, and gives the newest commit of the branch.
// Commits that a rewritten branch no longer has stay in dir.
func (f *Git) Mirror(ctx context.Context, url, branch, dir string) (commit string, err error) {
	if err := errors.Join(lang.CheckGitURL(url), lang.CheckRef(branch)); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, f.timeout())
	defer cancel()
	if err := f.bare(ctx, dir); err != nil {
		return "", err
	}
	if err := f.run(ctx, dir, io.Discard, "fetch", "-q", "--no-tags", "--no-auto-gc", url, "+refs/heads/"+branch+":"+branchRef); err != nil {
		return "", err
	}
	var out bytes.Buffer
	if err := f.run(ctx, dir, &out, "rev-parse", "--verify", branchRef+"^{commit}"); err != nil {
		return "", err
	}
	return strings.TrimSpace(out.String()), nil
}

// bare makes the bare repository dir, or leaves the one that is there.
func (f *Git) bare(ctx context.Context, dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return f.run(ctx, "", io.Discard, "init", "--bare", "-q", dir) // again does no harm
}

// Obtain makes sure that the bare repository dir, which it makes, has commit:
// it asks url for it if it must.
func (f *Git) Obtain(ctx context.Context, url, commit, dir string) error {
	if !commitPattern.MatchString(commit) {
		return fmt.Errorf("invalid commit %q", commit)
	}
	if err := lang.CheckGitURL(url); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, f.timeout())
	defer cancel()
	if err := f.bare(ctx, dir); err != nil {
		return err
	}
	if f.run(ctx, dir, io.Discard, "cat-file", "-e", commit+"^{commit}") == nil {
		return nil
	}
	return f.run(ctx, dir, io.Discard, "fetch", "-q", "--no-tags", "--no-auto-gc", url, commit)
}

// Commit is what a commit says of itself. Whoever makes one can write any
// name in it.
type Commit struct {
	Hash, Author, Email, Subject string
	At                           time.Time
}

// Describe reads a commit of the bare repository dir.
func (f *Git) Describe(ctx context.Context, dir, commit string) (Commit, error) {
	c := Commit{Hash: commit}
	if !commitPattern.MatchString(commit) {
		return c, fmt.Errorf("invalid commit %q", commit)
	}
	var out bytes.Buffer
	if err := f.run(ctx, dir, &out, "show", "-s", "--no-show-signature", "--format=%an%x00%ae%x00%s%x00%cI", commit); err != nil {
		return c, err
	}
	v := strings.Split(strings.TrimSpace(out.String()), "\x00")
	if len(v) != 4 {
		return c, fmt.Errorf("commit %s cannot be read", commit[:12])
	}
	var err error
	c.Author, c.Email, c.Subject = v[0], v[1], v[2]
	c.At, err = time.Parse(time.RFC3339, v[3])
	return c, err
}

// emptyTree is the hash that Git gives to a tree with nothing in it.
const emptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

// Diff is what changed between two commits of the bare repository dir, or all
// that is in to if from is empty: the list of the files, then their lines. It
// stops after size bytes, and says so. A mirror has no HEAD, so that no
// attribute of the commits hides a file from it.
func (f *Git) Diff(ctx context.Context, dir, from, to string, size int) (text string, whole bool, err error) {
	if from == "" {
		from = emptyTree
	}
	for _, c := range []string{from, to} {
		if !commitPattern.MatchString(c) {
			return "", false, fmt.Errorf("invalid commit %q", c)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, f.timeout())
	defer cancel()
	var out bytes.Buffer
	if err := f.run(ctx, dir, &limited{w: &out, n: size + 1}, "diff", "--no-color", "--no-ext-diff", "--no-textconv", "--no-renames", "--stat=120", "--patch", from, to, "--"); err != nil {
		return "", false, err
	}
	if out.Len() > size {
		return string(out.Bytes()[:size]), false, nil
	}
	return out.String(), true, nil
}

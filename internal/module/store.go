// Package module keeps the modules a project loads from Git
// (.specs/sidera-git-modules.md): it resolves a label to a commit, pins the
// commit and the hash of its files in sidera.lock, fetches and vendors them,
// and serves a run only the bytes the lockfile pins.
package module

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"

	"github.com/dihedron/sidera/internal/lang"
	"github.com/dihedron/sidera/internal/plugin"
)

// Where the modules of a project live, from its root: the cache, which is
// not versioned, and the vendored copies, which are.
const (
	CacheDir  = ".sidera/modules"
	VendorDir = "vendor/modules"
)

// States of a pinned module, for module list.
const (
	Vendored = "vendored"
	Cached   = "cached"
	Missing  = "missing"
	Mismatch = "mismatch"
)

// Rel is the place of a pinned module under base (CacheDir or VendorDir).
func Rel(base string, p plugin.ModulePin) string { return path.Join(base, p.Repo+"@"+p.Commit) }

// Store finds the modules sidera.lock pins in a project: the vendored copy,
// else the cache, else a fetch of the pinned commit unless Offline. Each is
// checked against its hash before it is used.
type Store struct {
	Root    string // the project root
	Lock    *plugin.Lock
	Fetcher Fetcher
	Offline bool

	checked map[string]string // rel dir -> hash, checked in this run
}

// Dir is the project-relative directory of the module repo at ref.
func (s *Store) Dir(ctx context.Context, repo, ref string) (string, error) {
	p := s.Lock.Module(repo, ref)
	if p == nil {
		return "", fmt.Errorf("%s%s@%s: not in sidera.lock: run sidera module lock", lang.GitPrefix, repo, ref)
	}
	if rel := Rel(VendorDir, *p); s.exists(rel) {
		return rel, s.check(rel, *p)
	}
	rel := Rel(CacheDir, *p)
	if !s.exists(rel) {
		if s.Offline {
			return "", fmt.Errorf("%s@%s: not in %s nor in %s, and the run is offline: run sidera module vendor", repo, short(p.Commit), CacheDir, VendorDir)
		}
		h, err := s.fetch(ctx, repo, p.Commit)
		if err != nil {
			return "", err
		}
		s.remember(rel, h)
	}
	return rel, s.check(rel, *p)
}

// Pin resolves ref, fetches its commit into the cache and hashes it. The
// cache is fetched afresh, so a changed cache never makes a pin. branch
// tells that ref is a branch, which moves.
func (s *Store) Pin(ctx context.Context, repo, ref string) (pin plugin.ModulePin, branch bool, err error) {
	commit, branch, err := s.Fetcher.Resolve(ctx, repo, ref)
	if err != nil {
		return pin, false, err
	}
	h, err := s.fetch(ctx, repo, commit)
	if err != nil {
		return pin, false, err
	}
	pin = plugin.ModulePin{Repo: repo, Ref: ref, Commit: commit, SHA256: h}
	s.remember(Rel(CacheDir, pin), h)
	return pin, branch, nil
}

// State tells whether a pinned module is vendored, cached or missing, and
// whether its files match the pin.
func (s *Store) State(p plugin.ModulePin) string {
	for _, c := range []struct{ base, state string }{{VendorDir, Vendored}, {CacheDir, Cached}} {
		if rel := Rel(c.base, p); s.exists(rel) {
			if s.check(rel, p) != nil {
				return Mismatch
			}
			return c.state
		}
	}
	return Missing
}

// vendorAttributes keep Git from changing the line ends of vendored files,
// which the hash covers.
const vendorAttributes = "* -text\n"

// Vendor copies a pinned module into VendorDir, checked.
func (s *Store) Vendor(ctx context.Context, p plugin.ModulePin) error {
	attrs := filepath.Join(s.Root, filepath.FromSlash(VendorDir), ".gitattributes")
	if _, err := os.Lstat(attrs); errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(attrs), 0o755); err != nil { // #nosec G301 -- a versioned directory of the project
			return fmt.Errorf("vendor: %w", err)
		}
		if err := os.WriteFile(attrs, []byte(vendorAttributes), 0o644); err != nil { // #nosec G306 -- as above
			return fmt.Errorf("vendor: %w", err)
		}
	}
	rel := Rel(VendorDir, p)
	if s.exists(rel) {
		return s.check(rel, p)
	}
	from, err := s.Dir(ctx, p.Repo, p.Ref)
	if err != nil {
		return err
	}
	final := filepath.Join(s.Root, filepath.FromSlash(rel))
	tmp, err := s.temp(filepath.Dir(final))
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	if err := copyTree(filepath.Join(s.Root, filepath.FromSlash(from)), tmp); err != nil {
		return fmt.Errorf("vendor %s@%s: %w", p.Repo, short(p.Commit), err)
	}
	if err := os.Rename(tmp, final); err != nil {
		return fmt.Errorf("vendor %s@%s: %w", p.Repo, short(p.Commit), err)
	}
	return s.check(rel, p)
}

func (s *Store) exists(rel string) bool {
	info, err := os.Lstat(filepath.Join(s.Root, filepath.FromSlash(rel)))
	return err == nil && info.IsDir()
}

// remember keeps the hash of a tree of files, so that a run computes it once.
func (s *Store) remember(rel, h string) {
	if s.checked == nil {
		s.checked = map[string]string{}
	}
	s.checked[rel] = h
}

// check compares the files of a module at rel with their hash in sidera.lock,
// and fails if anything was changed, added or removed since the module was
// locked. Each tree is read once for each store.
func (s *Store) check(rel string, p plugin.ModulePin) error {
	h, ok := s.checked[rel]
	if !ok {
		var err error
		if h, err = Hash(filepath.Join(s.Root, filepath.FromSlash(rel))); err != nil {
			return fmt.Errorf("%s@%s: %w", p.Repo, short(p.Commit), err)
		}
		s.remember(rel, h)
	}
	if h != p.SHA256 {
		return fmt.Errorf("%s@%s: the files do not match sidera.lock (changed since the lock?)", p.Repo, short(p.Commit))
	}
	return nil
}

// fetch writes commit into the cache, replacing what is there, and returns
// its hash.
func (s *Store) fetch(ctx context.Context, repo, commit string) (string, error) {
	final := filepath.Join(s.Root, filepath.FromSlash(CacheDir), filepath.FromSlash(repo)+"@"+commit)
	tmp, err := s.temp(filepath.Dir(final))
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	if err := s.Fetcher.Fetch(ctx, repo, commit, tmp); err != nil {
		return "", err
	}
	h, err := Hash(tmp)
	if err != nil {
		return "", fmt.Errorf("%s@%s: %w", repo, short(commit), err)
	}
	if err := os.RemoveAll(final); err != nil {
		return "", fmt.Errorf("%s@%s: %w", repo, short(commit), err)
	}
	if err := os.Rename(tmp, final); err != nil {
		return "", fmt.Errorf("%s@%s: %w", repo, short(commit), err)
	}
	return h, nil
}

// temp makes an empty directory next to where a module goes, so that a
// rename puts it in place whole.
func (s *Store) temp(parent string) (string, error) {
	if err := os.MkdirAll(parent, 0o755); err != nil { // #nosec G301 -- the files are read-only, the tree is browsable
		return "", fmt.Errorf("modules: %w", err)
	}
	tmp, err := os.MkdirTemp(parent, ".new-")
	if err != nil {
		return "", fmt.Errorf("modules: %w", err)
	}
	if err := os.Chmod(tmp, 0o755); err != nil { // #nosec G302 -- as above
		return "", fmt.Errorf("modules: %w", err)
	}
	return tmp, nil
}

// copyTree copies the regular files and directories of from into to, keeping
// the executable bit, read-only.
func copyTree(from, to string) error {
	src, err := os.OpenRoot(from)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	dst, err := os.OpenRoot(to)
	if err != nil {
		return err
	}
	defer func() { _ = dst.Close() }()
	return fs.WalkDir(src.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || name == "." {
			return err
		}
		if d.IsDir() {
			return dst.Mkdir(name, 0o755)
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s: not a regular file", name)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		f, err := src.Open(name)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		return write(dst, name, io.LimitReader(f, MaxFile+1), info.Size(), info.Mode()&0o111 != 0)
	})
}

func short(commit string) string { return commit[:min(12, len(commit))] }

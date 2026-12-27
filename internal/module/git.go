package module

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/dihedron/sidera/internal/lang"
)

// DefaultTimeout bounds one resolve or fetch.
const DefaultTimeout = 2 * time.Minute

var (
	commitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// Fetcher is where modules come from: Git today, an artifact repository
// such as Nexus tomorrow (backlog B-31).
type Fetcher interface {
	// Resolve gives the commit a ref names, and whether the ref moves.
	Resolve(ctx context.Context, repo, ref string) (commit string, branch bool, err error)
	// Fetch writes the files of commit into dest, an empty directory,
	// through Unpack's checks.
	Fetch(ctx context.Context, repo, commit, dest string) error
}

// Git fetches with the controller's git, with protocols restricted to https
// and ssh, no hooks, no submodules and no checkout (spec §5).
type Git struct {
	Binary  string            // the git binary, "git" if empty
	Timeout time.Duration     // per call, DefaultTimeout if zero
	URLs    map[string]string // repository -> URL, checked with lang.CheckGitURL
	Log     *slog.Logger
	// AllowFile lets file:// URLs through, for tests: no setting sets it.
	AllowFile bool
}

// URL is where repo is fetched from.
func (f *Git) URL(repo string) (string, error) {
	if err := lang.CheckRepo(repo); err != nil {
		return "", err
	}
	u, ok := f.URLs[repo]
	if !ok {
		return "https://" + repo + ".git", nil
	}
	if f.AllowFile && strings.HasPrefix(u, "file:///") {
		return u, nil
	}
	if err := lang.CheckGitURL(u); err != nil {
		return "", fmt.Errorf("%s: %w", repo, err)
	}
	return u, nil
}

// Resolve gives the commit a ref names, and whether the ref is a branch.
// A tag wins over a branch of the same name; an annotated tag is peeled.
func (f *Git) Resolve(ctx context.Context, repo, ref string) (commit string, branch bool, err error) {
	if err := lang.CheckRef(ref); err != nil {
		return "", false, err
	}
	if commitPattern.MatchString(ref) {
		return ref, false, nil
	}
	u, err := f.URL(repo)
	if err != nil {
		return "", false, err
	}
	ctx, cancel := context.WithTimeout(ctx, f.timeout())
	defer cancel()
	var out bytes.Buffer
	if err := f.run(ctx, "", &out, "ls-remote", u, "refs/tags/"+ref, "refs/tags/"+ref+"^{}", "refs/heads/"+ref); err != nil {
		return "", false, fmt.Errorf("%s@%s: %w", repo, ref, err)
	}
	refs := map[string]string{}
	sc := bufio.NewScanner(&out)
	for sc.Scan() {
		sha, name, ok := strings.Cut(sc.Text(), "\t")
		if ok && commitPattern.MatchString(sha) {
			refs[name] = sha
		}
	}
	for _, name := range []string{"refs/tags/" + ref + "^{}", "refs/tags/" + ref, "refs/heads/" + ref} {
		if sha, ok := refs[name]; ok {
			return sha, strings.HasPrefix(name, "refs/heads/"), nil
		}
	}
	return "", false, fmt.Errorf("%s@%s: no such tag or branch", repo, ref)
}

// Fetch writes the files of commit into dest, an empty directory, through a
// temporary bare repository and git archive: nothing of the repository runs.
func (f *Git) Fetch(ctx context.Context, repo, commit, dest string) error {
	if !commitPattern.MatchString(commit) {
		return fmt.Errorf("%s: invalid commit %q", repo, commit)
	}
	u, err := f.URL(repo)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, f.timeout())
	defer cancel()
	tmp, err := os.MkdirTemp("", "sidera-git-")
	if err != nil {
		return fmt.Errorf("%s: %w", repo, err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	f.logger().Debug("fetching module", "repo", repo, "commit", commit)
	wrap := func(err error) error { return fmt.Errorf("%s@%s: %w", repo, commit[:12], err) }
	if err := f.run(ctx, "", io.Discard, "init", "--bare", "-q", tmp); err != nil {
		return wrap(err)
	}
	if err := f.run(ctx, tmp, io.Discard, "fetch", "-q", "--depth", "1", "--no-tags", u, commit); err != nil {
		return wrap(err)
	}
	if err := f.Export(ctx, tmp, commit, dest); err != nil {
		return fmt.Errorf("%s: %w", repo, err)
	}
	return nil
}

// Export writes the files of commit, which the bare repository dir has, into
// dest, an empty directory: through git archive and Unpack's checks.
func (f *Git) Export(ctx context.Context, dir, commit, dest string) error {
	if !commitPattern.MatchString(commit) {
		return fmt.Errorf("invalid commit %q", commit)
	}
	ctx, cancel := context.WithTimeout(ctx, f.timeout())
	defer cancel()
	wrap := func(err error) error { return fmt.Errorf("commit %s: %w", commit[:12], err) }
	var tree bytes.Buffer
	if err := f.run(ctx, dir, &tree, "ls-tree", "-r", "-z", commit); err != nil {
		return wrap(err)
	}
	for e := range strings.SplitSeq(strings.TrimSuffix(tree.String(), "\x00"), "\x00") {
		if mode, _, _ := strings.Cut(e, " "); mode == "120000" || mode == "160000" {
			_, name, _ := strings.Cut(e, "\t")
			return wrap(fmt.Errorf("%q is a symbolic link or a submodule, which sidera does not follow", name))
		}
	}
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := Unpack(pr, dest)
		_, _ = io.Copy(io.Discard, pr)
		done <- err
	}()
	err := f.run(ctx, dir, pw, "archive", "--format=tar", commit)
	_ = pw.CloseWithError(err)
	if uerr := <-done; uerr != nil {
		return wrap(uerr)
	}
	if err != nil {
		return wrap(err)
	}
	return nil
}

// run executes git in dir, without a shell. Repositories are untrusted, so
// the settings close what could run code or read elsewhere: only https and
// ssh are allowed, hooks and submodules are off, the configuration of the
// system is ignored, and git never asks for a password. Files keep the bytes
// of the commit whatever the controller, as their hash is compared with
// sidera.lock. An error carries the end of what git wrote, or that ctx ended.
func (f *Git) run(ctx context.Context, dir string, stdout io.Writer, args ...string) error {
	git := f.Binary
	if git == "" {
		git = "git"
	}
	pre := []string{
		"-c", "protocol.allow=never", "-c", "protocol.https.allow=always", "-c", "protocol.ssh.allow=always",
		"-c", "core.hooksPath=/dev/null", "-c", "submodule.recurse=false",
		// the bytes of the commit, on every controller: the hash depends on them
		"-c", "core.autocrlf=false", "-c", "core.eol=lf",
	}
	if f.AllowFile {
		pre = append(pre, "-c", "protocol.file.allow=always")
	}
	cmd := exec.CommandContext(ctx, git, append(pre, args...)...) // #nosec G204 -- no shell; arguments checked by CheckRepo, CheckRef, CheckGitURL
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=", "SSH_ASKPASS=", "GIT_CONFIG_NOSYSTEM=1")
	cmd.Stdout = stdout
	var stderr bytes.Buffer
	cmd.Stderr = &limited{w: &stderr, n: 2048}
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if ctx.Err() != nil {
			msg = ctx.Err().Error()
		}
		return fmt.Errorf("git %s: %w: %s", args[0], err, msg)
	}
	return nil
}

// timeout is the deadline of a call of git: the one set, or the default.
func (f *Git) timeout() time.Duration {
	if f.Timeout > 0 {
		return f.Timeout
	}
	return DefaultTimeout
}

// logger is the logger of the caller, or one that drops everything.
func (f *Git) logger() *slog.Logger {
	if f.Log != nil {
		return f.Log
	}
	return slog.New(slog.DiscardHandler)
}

// limited keeps the first n bytes written to it.
type limited struct {
	w io.Writer
	n int
}

// Write keeps the first n bytes and drops the rest, but says that it wrote
// all, so that the process that writes goes on.
func (l *limited) Write(p []byte) (int, error) {
	if l.n > 0 {
		k := min(len(p), l.n)
		_, _ = l.w.Write(p[:k])
		l.n -= k
	}
	return len(p), nil
}

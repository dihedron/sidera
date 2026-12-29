package std

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dihedron/sidera/pkg/sdk"
)

// What file.tree sends at most: more belongs into a package or an archive.
const (
	maxTreeEntries = 10_000
	maxTreeBytes   = 1 << 30
	namesInDiff    = 20
)

type treeIn struct {
	Src     string   `sidera:"src,required,project_file" doc:"a directory of the project"`
	Dest    sdk.Path `sidera:"dest,required" doc:"the directory on the host; the one above it must exist"`
	Mode    string   `sidera:"mode" doc:"octal, of all files (default: as they are; for a new one 0755 if that of the project is executable, else 0644)"`
	DirMode string   `sidera:"dir_mode" doc:"octal, of all directories, dest too (default: as they are; 0755 for a new one)"`
	Owner   string   `sidera:"owner" doc:"of all files and directories, by name or number"`
	Group   string   `sidera:"group" doc:"of all files and directories, by name or number"`
	Delete  bool     `sidera:"delete" doc:"remove what is in dest and not in src"`
}

type treeOut struct {
	Path    string   `sidera:"path" doc:"the directory"`
	Files   []string `sidera:"files" doc:"the files that are new or have another content, below path, sorted"`
	Removed int      `sidera:"removed" doc:"how many files and directories were removed"`
}

// treeEntry is a file or a directory of the project.
type treeEntry struct {
	name string // below the tree, with slashes; "." is the tree itself
	dir  bool
	mode string // for a new one
	sum  string
	size int64
}

// readTree lists a directory of the project with the checksums of its files,
// each directory before what is in it. Links and special files are refused: a
// link could lead out of the project, or on the host out of dest.
func readTree(root string) (entries []treeEntry, err error) {
	var bytes int64
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return sdk.Errorf("local_file", "%v", err)
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return sdk.Errorf("local_file", "%v", err)
		}
		e := treeEntry{name: filepath.ToSlash(rel), dir: d.IsDir(), mode: "755", sum: "-"}
		switch {
		case e.name == "." && !e.dir:
			return sdk.Errorf("local_file", "%s is not a directory: file.copy sends a file", root)
		case strings.ContainsFunc(e.name, func(r rune) bool { return r < ' ' || r == 0x7f || r == '\\' }):
			return sdk.Errorf("local_file", "%q: a name with a control character or a backslash cannot be sent", e.name)
		case len(entries) >= maxTreeEntries:
			return sdk.Errorf("too_large", "%s has more than %d files and directories: send an archive with file.unpack", root, maxTreeEntries)
		case !e.dir && !d.Type().IsRegular():
			return sdk.Errorf("local_file", "%s is neither a file nor a directory: links and special files are not sent", p)
		}
		if !e.dir {
			info, err := d.Info()
			if err != nil {
				return sdk.Errorf("local_file", "%v", err)
			}
			if bytes += info.Size(); bytes > maxTreeBytes {
				return sdk.Errorf("too_large", "%s has more than %d bytes: send an archive with file.unpack", root, maxTreeBytes)
			}
			if info.Mode()&0o111 == 0 {
				e.mode = "644"
			}
			if e.sum, e.size, err = localSum(p); err != nil {
				return err
			}
		}
		entries = append(entries, e)
		return nil
	})
	return entries, err
}

// manifest is the tree as the scriptlet reads it.
func manifest(entries []treeEntry) []byte {
	var b strings.Builder
	for _, e := range entries {
		kind, name := "f", "./"+e.name
		if e.dir {
			kind = "d"
		}
		if e.name == "." {
			name = "."
		}
		fmt.Fprintf(&b, "%s %s %s %s\n", kind, e.mode, e.sum, name)
	}
	return []byte(b.String())
}

// treeChanges is what "look" of tree.sh reports.
type treeChanges struct {
	added, attrs []treeEntry
	send         []sending // the new files and those with another content
	replaced     []treeEntry
	extra        []string // the first of those to be removed
	extras       int
}

// sending is a file on its way, with what it has on the host.
type sending struct {
	treeEntry
	uid, gid int
}

// changesOf reads the answer of the host. It is checked, as a host may say
// anything.
func changesOf(out string, entries []treeEntry, a attributes) (c treeChanges, err error) {
	bad := func(line string) (treeChanges, error) {
		return treeChanges{}, sdk.Errorf("error", "cannot read what the host says of the tree: %q", line)
	}
	complete := false
	for line := range strings.Lines(out) {
		line = strings.TrimSuffix(line, "\n")
		kind, rest, _ := strings.Cut(line, " ")
		switch kind {
		case "x":
			c.extra = append(c.extra, strings.ReplaceAll(rest, "\x01", `\n`))
			continue
		case "X":
			if c.extras, err = strconv.Atoi(rest); err != nil || c.extras < len(c.extra) {
				return bad(line)
			}
			complete = true
			continue
		}
		f := strings.Fields(rest)
		n := 0
		if len(f) > 0 {
			n, _ = strconv.Atoi(f[0])
		}
		if n < 1 || n > len(entries) {
			return bad(line)
		}
		e := entries[n-1]
		if a.mode != "" && !e.dir {
			e.mode = a.mode
		}
		switch {
		case kind == "n" && len(f) == 1:
			c.added = append(c.added, e)
			if !e.dir {
				c.send = append(c.send, sending{treeEntry: e})
			}
		case kind == "a" && len(f) == 1:
			c.attrs = append(c.attrs, e)
		case kind == "c" && len(f) == 4 && !e.dir && modePattern.MatchString("0"+strings.Repeat("0", max(0, 3-len(f[1])))+f[1]):
			uid, err1 := strconv.Atoi(f[2])
			gid, err2 := strconv.Atoi(f[3])
			if err1 != nil || err2 != nil {
				return bad(line)
			}
			if a.mode == "" {
				e.mode = f[1]
			}
			c.replaced = append(c.replaced, e)
			c.send = append(c.send, sending{e, uid, gid})
		default:
			return bad(line)
		}
	}
	if !complete {
		return bad("")
	}
	return c, nil
}

// diff gives the numbers, and the first names of each kind.
func (c treeChanges) diff(root sdk.Path) string {
	var b strings.Builder
	part := func(what string, n int, names []string) {
		if n == 0 {
			return
		}
		fmt.Fprintf(&b, "%s: %s: %d\n", root, what, n)
		for _, name := range names[:min(len(names), namesInDiff)] {
			fmt.Fprintf(&b, "  %s\n", name)
		}
		if more := n - namesInDiff; more > 0 {
			fmt.Fprintf(&b, "  and %d more\n", more)
		}
	}
	names := func(es []treeEntry) (out []string) {
		for _, e := range es {
			name := e.name
			if e.dir && name != "." {
				name += "/"
			}
			out = append(out, name)
		}
		return out
	}
	part("new", len(c.added), names(c.added))
	part("another content", len(c.replaced), names(c.replaced))
	part("another mode, owner or group", len(c.attrs), names(c.attrs))
	part("to be removed", c.extras, c.extra)
	return b.String()
}

// fileTree plans file.tree: dest is the same as a directory of the project.
// The host compares, by checksum, and says what differs by number; only the
// files that do are sent, as one archive with their modes and owners, into a
// private directory within dest, from where each takes its place in one step.
// Then the host compares again, and refuses if a file that it was not sent
// differs by now.
func (e Env) fileTree(ctx sdk.Ctx, h sdk.Host, in treeIn) (p sdk.Plan[treeOut], _ func(*treeOut) error, err error) {
	p.Out = treeOut{Path: string(in.Dest), Files: []string{}}
	a, err := attrsOf(in.Mode, in.Owner, in.Group)
	if err != nil {
		return p, nil, err
	}
	dirs, err := attrsOf(in.DirMode, "", "")
	if err != nil {
		return p, nil, err
	}
	src := e.local(in.Src)
	entries, err := readTree(src)
	if err != nil {
		return p, nil, err
	}
	if in.Delete && !slices.ContainsFunc(entries, func(e treeEntry) bool { return !e.dir }) {
		return p, nil, sdk.Errorf("local_file", "%s has no files: with delete, that would empty %s", in.Src, in.Dest)
	}
	s, err := look(ctx, h, in.Dest, false)
	if err != nil {
		return p, nil, err
	}
	stage, list := ".sr."+ctx.Key(), manifest(entries)
	run := func(action string, stdin []byte) (*sdk.Output, error) {
		return do(ctx, h, sdk.Script{Name: "tree", Args: []string{action, string(in.Dest), stage, a.mode, dirs.mode, a.owner, a.group, flag(in.Delete)}, Stdin: stdin})
	}
	o, err := run("look", list)
	if err != nil {
		return p, nil, err
	}
	if o.Truncated {
		return p, nil, sdk.Errorf("too_large", "%s: the answer of the host is too long", in.Dest)
	}
	c, err := changesOf(string(o.Stdout), entries, a)
	if err != nil {
		return p, nil, err
	}
	p.Diff = c.diff(in.Dest)
	p.Changed = p.Diff != ""
	p.Out.Removed = c.extras
	for _, f := range c.send {
		p.Out.Files = append(p.Out.Files, f.name)
	}
	slices.Sort(p.Out.Files)
	if runtime.GOOS == "windows" && a.mode == "" && len(c.send) > len(c.replaced) {
		return p, nil, invalid("mode: this controller runs Windows, which does not know the files that can be executed")
	}
	return p, func(*treeOut) (applyErr error) {
		if s.Type == "absent" {
			if err := s.place(in.Dest); err != nil {
				return err
			}
		}
		if len(c.send) > 0 {
			have, err := h.Features(ctx, "tar")
			if err != nil {
				return err
			}
			if have["tar"] == "" {
				return sdk.Errorf("missing_tool", "file.tree needs tar, which is not installed")
			}
		}
		if _, err := run("begin", nil); err != nil {
			return err
		}
		staged := path.Join(string(in.Dest), stage)
		defer func() { // also when the call is cancelled
			cleanup := ctx
			var cancel context.CancelFunc
			cleanup.Context, cancel = context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			if applyErr != nil {
				applyErr = errors.Join(applyErr, set(cleanup, h, "absent", sdk.Path(staged), "1"))
			}
		}()
		if len(c.send) > 0 {
			if err := sendTree(ctx, h, src, path.Join(staged, "archive"), c.send); err != nil {
				return err
			}
		}
		_, err := run("set", list)
		return err
	}, nil
}

// sendTree sends files as one archive to dest on the host.
func sendTree(ctx sdk.Ctx, h sdk.Host, root, dest string, files []sending) error {
	r, w := io.Pipe()
	packed := make(chan error, 1)
	go func() {
		err := packTree(w, root, files)
		_ = w.CloseWithError(err) // it always returns nil
		packed <- err
	}()
	err := h.Put(ctx, dest, 0o600, "", r)
	_ = r.Close() // which ends the packing if the host took less
	if mine := <-packed; mine != nil && !errors.Is(mine, io.ErrClosedPipe) {
		return mine // the reason, not what the transfer made of it
	}
	return err
}

// packTree writes the archive. A file that changed since the plan was made is
// an error: what is sent is what the diff was about.
func packTree(out io.Writer, root string, files []sending) error {
	w := tar.NewWriter(out)
	now := time.Now()
	for _, f := range files {
		mode, err := strconv.ParseInt(f.mode, 8, 32)
		if err != nil {
			return err
		}
		if err := w.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "./" + f.name, Size: f.size, Mode: mode, Uid: f.uid, Gid: f.gid, ModTime: now}); err != nil {
			return err
		}
		if err := packFile(w, filepath.Join(root, filepath.FromSlash(f.name)), f.treeEntry); err != nil {
			return err
		}
	}
	return w.Close()
}

func packFile(w io.Writer, file string, e treeEntry) error {
	f, err := os.Open(file) //nolint:gosec // the course names its files
	if err != nil {
		return sdk.Errorf("local_file", "%v", err)
	}
	defer func() { _ = f.Close() }()
	s := sha256.New()
	n, err := io.Copy(io.MultiWriter(w, s), io.LimitReader(f, e.size))
	if errors.Is(err, io.ErrClosedPipe) {
		return err
	}
	if err != nil {
		return sdk.Errorf("local_file", "%s: %v", file, err)
	}
	if n != e.size || hex.EncodeToString(s.Sum(nil)) != e.sum {
		return sdk.Errorf("local_file", "%s was changed while it was sent", file)
	}
	return nil
}

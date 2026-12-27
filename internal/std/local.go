package std

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/dihedron/sidera/pkg/sdk"
)

type localReadIn struct {
	Src string `sidera:"src,required,project_file" doc:"a file of the project"`
}

type localReadOut struct {
	Content string `sidera:"content" doc:"as text; bytes that are not UTF-8 are replaced"`
}

type localWriteIn struct {
	Dest      string `sidera:"dest,required" doc:"a file of the project, relative to its directory"`
	Content   string `sidera:"content" doc:"text, up to 16 MiB; not a secret"`
	Mode      string `sidera:"mode,default=0644" doc:"octal, such as \"0600\""`
	Overwrite bool   `sidera:"overwrite" doc:"replace a file that is there and differs; without it, such a file fails the call"`
}

type localWriteOut struct {
	Path string `sidera:"path" doc:"the file, relative to the project"`
}

// localOps read the controller's files: a course sees them only through an
// operation, whose result replay returns (spec §3 and §6).
func localOps(e Env) []sdk.Operation {
	return append(e.keyOps(),
		sdk.LocalOp[localWriteIn, localWriteOut]{
			Name: "write", Doc: "Write text to a file of the project on the controller; a different file there is replaced only with overwrite = True", Effect: sdk.Ensures,
			Check: func(_ sdk.Ctx, in localWriteIn) (sdk.Plan[localWriteOut], error) {
				return e.planWrite(in)
			},
			Apply: func(_ sdk.Ctx, in localWriteIn, _ sdk.Plan[localWriteOut]) (localWriteOut, error) {
				return e.write(in)
			},
		},
		sdk.LocalOp[localReadIn, localReadOut]{
			Name: "read", Doc: "Read a file of the project on the controller; it changes nothing", Effect: sdk.Reads,
			Check: func(_ sdk.Ctx, in localReadIn) (p sdk.Plan[localReadOut], err error) {
				b, err := readLocal(e.local(in.Src))
				p.Out.Content = strings.ToValidUTF8(string(b), "\uFFFD")
				return p, err
			},
		},
	)
}

// planWrite compares the file at in.Dest with what the course wants there.
func (e Env) planWrite(in localWriteIn) (sdk.Plan[localWriteOut], error) {
	name := filepath.Clean(filepath.FromSlash(in.Dest))
	p := sdk.Plan[localWriteOut]{Out: localWriteOut{Path: filepath.ToSlash(name)}}
	if !filepath.IsLocal(name) {
		return p, sdk.Errorf("local_file", "%s: not a path inside the project", in.Dest)
	}
	if !modePattern.MatchString(in.Mode) {
		return p, invalid("mode %q: want octal digits, such as \"0644\"", in.Mode)
	}
	m, _ := strconv.ParseUint(in.Mode, 8, 32) // the pattern allows octal digits only
	if m > 0o777 {
		return p, invalid("mode %q: only permission bits, up to 0777", in.Mode)
	}
	if len(in.Content) > maxLocal {
		return p, sdk.Errorf("local_file", "%s: content larger than %d bytes", in.Dest, maxLocal)
	}
	root, err := os.OpenRoot(e.Root)
	if err != nil {
		return p, sdk.Errorf("local_file", "%v", err)
	}
	defer func() { _ = root.Close() }()
	want := []byte(in.Content)
	fi, err := root.Stat(name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		p.Changed, p.Diff = true, diff(p.Out.Path, nil, want)
		return p, nil
	case err != nil:
		return p, sdk.Errorf("local_file", "%s: %v", in.Dest, err)
	case !fi.Mode().IsRegular():
		return p, sdk.Errorf("local_file", "%s: not a regular file", in.Dest)
	}
	var before []byte
	if fi.Size() <= maxLocal {
		if before, err = root.ReadFile(name); err != nil {
			return p, sdk.Errorf("local_file", "%s: %v", in.Dest, err)
		}
	}
	p.Diff = diff(p.Out.Path, before, want)
	// shortcut: Windows keeps no Unix permissions, so only the content counts there
	if perm := fi.Mode().Perm(); runtime.GOOS != "windows" && perm != fs.FileMode(m) {
		p.Diff += fmt.Sprintf("%s: mode %04o -> %04o\n", p.Out.Path, perm, m)
	}
	p.Changed = p.Diff != "" || !bytes.Equal(before, want)
	if p.Changed && !in.Overwrite {
		return p, sdk.Errorf("local_file", "%s is there and differs: overwrite = True replaces it", in.Dest)
	}
	return p, nil
}

// write writes what planWrite found missing or different.
func (e Env) write(in localWriteIn) (localWriteOut, error) {
	p, err := e.planWrite(in)
	if err != nil || !p.Changed {
		return p.Out, err
	}
	m, _ := strconv.ParseUint(in.Mode, 8, 32) // checked by planWrite
	return p.Out, e.put(p.Out.Path, []byte(in.Content), fs.FileMode(m), true)
}

// put puts the content in a temporary file next to path, a file of the
// project, and renames it, so a reader never sees half of it. Without
// replace, a file that is there stays, also one that somebody made in the
// meantime, and the call fails.
func (e Env) put(path string, content []byte, perm fs.FileMode, replace bool) error {
	root, err := os.OpenRoot(e.Root)
	if err != nil {
		return sdk.Errorf("local_file", "%v", err)
	}
	defer func() { _ = root.Close() }()
	name := filepath.FromSlash(path)
	if err := root.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		return sdk.Errorf("local_file", "%s: %v", path, err)
	}
	var r [8]byte
	_, _ = rand.Read(r[:]) // never fails
	tmp := filepath.Join(filepath.Dir(name), "."+filepath.Base(name)+".sidera-"+hex.EncodeToString(r[:]))
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return sdk.Errorf("local_file", "%s: %v", path, err)
	}
	_, err = f.Write(content)
	err = errors.Join(err, f.Sync(), f.Close(), root.Chmod(tmp, perm)) // Chmod: past the umask
	switch {
	case err != nil:
	case replace:
		err = root.Rename(tmp, name)
	default:
		err = root.Link(tmp, name) // unlike Rename, it fails if name is there
	}
	if err != nil || !replace {
		_ = root.Remove(tmp)
	}
	if err != nil {
		return sdk.Errorf("local_file", "%s: %v", path, err)
	}
	return nil
}

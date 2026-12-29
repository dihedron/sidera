package std

import (
	"archive/tar"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// planted makes files; a name that ends in a slash is a directory.
func planted(t testing.TB, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, data := range files {
		p := filepath.Join(root, name)
		dir, mode := filepath.Dir(p), os.FileMode(0o600)
		if strings.HasSuffix(name, "/") {
			dir = p
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if dir == p {
			continue
		}
		if strings.HasPrefix(data, "#!") {
			mode = 0o700
		}
		if err := os.WriteFile(p, []byte(data), mode); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestReadTree(t *testing.T) {
	root := planted(t, map[string]string{"a/b c": "x", "a/run": "#!/bin/sh\n", "empty/": ""})
	entries, err := readTree(root)
	if err != nil {
		t.Fatal(err)
	}
	want := "d 755 - .\nd 755 - ./a\nf 644 " + checksum([]byte("x")) + " ./a/b c\nf 755 " + checksum([]byte("#!/bin/sh\n")) + " ./a/run\nd 755 - ./empty\n"
	if runtime.GOOS == "windows" { // which has no executable files: file.tree wants a mode there
		want = strings.ReplaceAll(want, "f 755", "f 644")
	}
	if got := string(manifest(entries)); got != want {
		t.Errorf("got\n%swant\n%s", got, want)
	}
	for name, add := range map[string]func(string) error{
		"nothing":      func(r string) error { return os.RemoveAll(r) },
		"a link":       func(r string) error { return os.Symlink("/etc", filepath.Join(r, "l")) },
		"a line break": func(r string) error { return os.WriteFile(filepath.Join(r, "a\nb"), nil, 0o600) },
		"a backslash":  func(r string) error { return os.WriteFile(filepath.Join(r, `a\b`), nil, 0o600) },
		"too large": func(r string) error {
			if err := os.WriteFile(filepath.Join(r, "big"), nil, 0o600); err != nil {
				return err
			}
			return os.Truncate(filepath.Join(r, "big"), maxTreeBytes+1)
		},
	} {
		if runtime.GOOS == "windows" && (name == "a line break" || name == "a backslash") {
			continue // no file there can have it
		}
		r := planted(t, map[string]string{"f": ""})
		if err := add(r); err != nil {
			t.Fatal(err)
		}
		if got, err := readTree(r); err == nil {
			t.Errorf("%s: %v", name, got)
		}
	}
	if _, err := readTree(filepath.Join(root, "a", "run")); err == nil || !strings.Contains(err.Error(), "file.copy") {
		t.Errorf("a file: %v", err)
	}
}

// A file that changes after the plan is not sent as if it were the old one.
func TestPackTree(t *testing.T) {
	root := planted(t, map[string]string{"f": "one"})
	files := []sending{{treeEntry: treeEntry{name: "f", mode: "640", sum: checksum([]byte("one")), size: 3}, uid: 5, gid: 6}}
	var b bytes.Buffer
	if err := packTree(&b, root, files); err != nil {
		t.Fatal(err)
	}
	r := tar.NewReader(&b)
	h, err := r.Next()
	if err != nil || h.Name != "./f" || h.Mode != 0o640 || h.Uid != 5 || h.Gid != 6 || h.Uname != "" {
		t.Errorf("%+v, %v", h, err)
	}
	if got, err := io.ReadAll(r); string(got) != "one" || err != nil {
		t.Errorf("%q, %v", got, err)
	}
	for _, data := range []string{"two", "on", "longer"} {
		if err := os.WriteFile(filepath.Join(root, "f"), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		err := packTree(io.Discard, root, files)
		if data == "longer" { // no more than the plan had goes out
			if err == nil {
				t.Error("a longer file")
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), "was changed while it was sent") {
			t.Errorf("%q: %v", data, err)
		}
	}
}

// FuzzTreeChanges reads what a host may answer.
func FuzzTreeChanges(f *testing.F) {
	f.Add("n 1\nn 2\nc 3 644 0 0\na 4\nx old\nX 1\n", "")
	f.Add("X 0\n", "600")
	f.Add("c 1 644 0 0\n", "")
	f.Add("X 99999999999999999999\n", "")
	entries := []treeEntry{{name: ".", dir: true}, {name: "a", dir: true}, {name: "a/f", mode: "644"}, {name: "g", mode: "755"}}
	f.Fuzz(func(t *testing.T, out, mode string) {
		if mode != "" {
			mode = "600"
		}
		c, err := changesOf(out, entries, attributes{mode: mode})
		if err != nil {
			return
		}
		for _, s := range c.send {
			if s.dir || !modePattern.MatchString("0"+strings.Repeat("0", max(0, 3-len(s.mode)))+s.mode) {
				t.Fatalf("%+v", s)
			}
		}
		_ = c.diff("/d")
	})
}

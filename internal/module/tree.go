package module

import (
	"archive/tar"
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
	"strings"
	"unicode"
	"unicode/utf8"
)

// Caps of a module's tree: a file as large as the largest module source
// (lang.MaxModuleSize), and the tree as a whole.
const (
	MaxFile  = 4 << 20
	MaxFiles = 10000
	MaxTree  = 256 << 20
)

// checkName refuses a file name that leaves the tree or that the hash's
// record could not tell apart.
func checkName(name string) error {
	if name == "" || len(name) > 1024 || !utf8.ValidString(name) || strings.ContainsFunc(name, func(r rune) bool { return unicode.IsControl(r) || r == '\\' }) ||
		path.Clean(name) != name || strings.HasPrefix(name, "/") || name == "." || name == ".." || strings.HasPrefix(name, "../") {
		return fmt.Errorf("invalid file name %q", name)
	}
	return nil
}

// Unpack writes the regular files and directories of a tar archive into dir,
// an empty directory: files are read-only (0444, 0555 if executable), except
// on Windows.
// Links, devices, names out of the tree and files over the caps are refused.
func Unpack(r io.Reader, dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("unpack: %w", err)
	}
	defer func() { _ = root.Close() }()
	tr := tar.NewReader(r)
	var files int
	var total int64
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("unpack: %w", err)
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			continue // git archive's commit id
		}
		name := strings.TrimSuffix(h.Name, "/")
		if err := checkName(name); err != nil {
			return fmt.Errorf("unpack: %w", err)
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(name, 0o755); err != nil {
				return fmt.Errorf("unpack %s: %w", name, err)
			}
			continue
		case tar.TypeReg:
		default:
			return fmt.Errorf("unpack %s: not a regular file or a directory (links and submodules are refused)", name)
		}
		if files++; files > MaxFiles {
			return fmt.Errorf("unpack: more than %d files", MaxFiles)
		}
		if h.Size > MaxFile {
			return fmt.Errorf("unpack %s: larger than %d bytes", name, MaxFile)
		}
		if total += h.Size; total > MaxTree {
			return fmt.Errorf("unpack: more than %d bytes in all", MaxTree)
		}
		if d := path.Dir(name); d != "." {
			if err := root.MkdirAll(d, 0o755); err != nil {
				return fmt.Errorf("unpack %s: %w", name, err)
			}
		}
		if err := write(root, name, tr, h.Size, h.Mode&0o111 != 0); err != nil {
			return fmt.Errorf("unpack %s: %w", name, err)
		}
	}
}

// write makes a file of a module from an archive, inside root. It never
// writes over a file, reads at most MaxFile bytes, and fails when the size is
// not the one that the header of the archive says. The file ends read-only,
// so that nobody edits the copy in the cache by mistake.
func write(root *os.Root, name string, r io.Reader, size int64, exec bool) error {
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(r, MaxFile+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if n != size {
		return fmt.Errorf("%d bytes, the header says %d", n, size)
	}
	if runtime.GOOS == "windows" {
		return nil // read-only files there would stop the cache's own updates
	}
	mode := os.FileMode(0o444)
	if exec {
		mode = 0o555
	}
	return root.Chmod(name, mode)
}

// Hash is the hash of a module's tree: the SHA-256 of the sorted records
// "path\0size\0sha256\n" of its regular files. It leaves out the mode,
// which Windows does not keep, so a lock verifies on every controller.
// Anything but files and directories is refused.
func Hash(dir string) (string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", fmt.Errorf("hash: %w", err)
	}
	defer func() { _ = root.Close() }()
	var records []string
	var total int64
	err = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if err := checkName(name); err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s: not a regular file", name)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if len(records) >= MaxFiles || info.Size() > MaxFile {
			return fmt.Errorf("%s: over the caps of a module", name)
		}
		if total += info.Size(); total > MaxTree {
			return fmt.Errorf("more than %d bytes in all", MaxTree)
		}
		sum, err := fileHash(root, name)
		if err != nil {
			return err
		}
		records = append(records, fmt.Sprintf("%s\x00%d\x00%s\n", name, info.Size(), sum))
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("hash %s: %w", filepath.Base(dir), err)
	}
	slices.Sort(records)
	h := sha256.New()
	for _, r := range records {
		_, _ = io.WriteString(h, r)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// fileHash is the SHA-256 of a file inside root, in hexadecimal.
func fileHash(root *os.Root, name string) (string, error) {
	f, err := root.Open(name)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, io.LimitReader(f, MaxFile+1)); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

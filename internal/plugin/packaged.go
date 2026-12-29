package plugin

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dihedron/sidera/pkg/semver"
)

// PackagesDir is where the packages of the operating system put plugins, laid
// out as DataDir is (.specs/sidera-plugin-packages.md). Nothing starts from
// there: Install copies a plugin to DataDir, as an upgrade of its package would
// otherwise take away the version that a project pins.
const PackagesDir = "/usr/lib/sidera/plugins"

// Packaged lists the plugins in dir for this platform, by name, the newest
// version of each first. What is no plugin there is left out.
func Packaged(dir string) ([]Pin, error) {
	paths, err := filepath.Glob(Binary(dir, "*", "*"))
	if err != nil {
		return nil, fmt.Errorf("packaged plugins: %w", err)
	}
	var out []Pin
	for _, path := range paths {
		version := filepath.Dir(filepath.Dir(path))
		p := Pin{Name: filepath.Base(filepath.Dir(version)), Version: filepath.Base(version)}
		if CheckName(p.Name, p.Version) == nil && Binary(dir, p.Name, p.Version) == path {
			out = append(out, p)
		}
	}
	slices.SortFunc(out, func(a, b Pin) int {
		if c := strings.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		// CheckName has read both
		v, _ := semver.ParseVersion(a.Version)
		w, _ := semver.ParseVersion(b.Version)
		return w.Compare(v)
	})
	return out, nil
}

// FindPackaged gives the version and the binary of a plugin in dir. Without a
// version it takes the newest.
func FindPackaged(dir, name, version string) (found, file string, err error) {
	if version != "" { // the error can then say why
		file = Binary(dir, name, version)
		if _, err := os.Stat(file); err == nil {
			return version, file, nil
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", "", fmt.Errorf("plugin %s: %w", name, err)
		}
	}
	ps, err := Packaged(dir)
	if err != nil {
		return "", "", err
	}
	i := slices.IndexFunc(ps, func(p Pin) bool { return p.Name == name })
	switch {
	case i < 0:
		return "", "", fmt.Errorf("plugin %s: no package has put it in %s: install the package sidera-%s-plugin, or give NAME@VERSION and the FILE of its binary", name, dir, name)
	case version != "":
		return "", "", fmt.Errorf("plugin %s: the package has version %s, not %s", name, ps[i].Version, version)
	}
	return ps[i].Version, Binary(dir, name, ps[i].Version), nil
}

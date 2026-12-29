package std

import (
	"cmp"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/dihedron/sidera/pkg/sdk"
)

type sysctlIn struct {
	Values map[string]string `sidera:"values" doc:"the value of each parameter, by name, such as {\"net.ipv4.ip_forward\": \"1\"}"`
	Absent []string          `sidera:"absent" doc:"parameters to take out of the file; the running system keeps their values until it restarts"`
	File   string            `sidera:"file,default=90-sidera.conf" doc:"name of the file in /etc/sysctl.d; hosts without that directory have /etc/sysctl.conf only, and use it"`
	Live   bool              `sidera:"live,default=true" doc:"set the values in the running system too, and not only for the next start"`
}

type sysctlOut struct {
	Path string `sidera:"path" doc:"the file that the next start reads"`
}

var (
	sysctlPattern     = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_./:@-]*$`)
	sysctlFilePattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*\.conf$`)
	dotsAndSlashes    = strings.NewReplacer(".", "/", "/", ".")
)

// sysctlKey is the name of a parameter as a path below /proc/sys, by which two
// names compare. If the first separator is a dot, dots separate and a slash
// stands for a dot, as in net.ipv4.conf.eth0/100.rp_filter; else it is a path.
func sysctlKey(name string) string {
	if i := strings.IndexAny(name, "./"); i >= 0 && name[i] == '.' {
		return dotsAndSlashes.Replace(name)
	}
	return name
}

// sysctlSame compares two values as the kernel does, which prints tabs where
// people write blanks.
func sysctlSame(a, b string) bool {
	return slices.Equal(strings.Fields(a), strings.Fields(b))
}

// parseSysctl reads a line of a file of parameters; ok is false for one that
// sets none by its name: a comment, or a pattern, which never wins over a name.
func parseSysctl(line string) (key, value string, ok bool) {
	line = strings.TrimSpace(line)
	if line == "" || line[0] == '#' || line[0] == ';' {
		return "", "", false
	}
	name, value, ok := strings.Cut(strings.TrimPrefix(line, "-"), "=")
	name = strings.TrimSpace(name)
	if !ok || name == "" || strings.ContainsAny(name, "*?[") {
		return "", "", false
	}
	return sysctlKey(name), strings.TrimSpace(value), true
}

// checkSysctl refuses what would not be one parameter with one value. It gives
// the name of each parameter to set by its key.
func checkSysctl(in sysctlIn) (map[string]string, error) {
	if !sysctlFilePattern.MatchString(in.File) {
		return nil, invalid("file %q: want the name of a file in /etc/sysctl.d, which ends in .conf", in.File)
	}
	names := map[string]string{}
	for _, name := range slices.Concat(slices.Sorted(maps.Keys(in.Values)), in.Absent) {
		key := sysctlKey(name)
		if !sysctlPattern.MatchString(name) || path.Clean(key) != key {
			return nil, invalid("%q is not the name of a kernel parameter, such as \"vm.swappiness\"", name)
		}
		if names[key] != "" {
			return nil, invalid("the parameter %s is there twice", name)
		}
		names[key] = name
	}
	for name, v := range in.Values {
		if strings.TrimSpace(v) == "" || strings.ContainsFunc(v, func(r rune) bool { return r < ' ' && r != '\t' || r == 0x7f }) {
			return nil, invalid("%s: %q cannot be a value: want one line, which is not empty", name, v)
		}
	}
	for _, name := range in.Absent {
		delete(names, sysctlKey(name))
	}
	return names, nil
}

// editSysctl gives the text of a file with the values, and without the absent
// ones. Other lines stay as they are. A second line of a parameter goes, as the
// last one would win.
func editSysctl(s string, in sysctlIn) string {
	want, gone := map[string]string{}, map[string]bool{}
	for name := range in.Values {
		want[sysctlKey(name)] = name
	}
	for _, name := range in.Absent {
		gone[sysctlKey(name)] = true
	}
	var b strings.Builder
	for raw := range strings.Lines(s) {
		key, value, ok := parseSysctl(raw)
		name := want[key]
		switch {
		case !ok || !gone[key] && name == "":
		case gone[key]:
			continue
		default:
			gone[key] = true
			delete(want, key)
			if !sysctlSame(value, in.Values[name]) {
				raw = name + " = " + strings.TrimSpace(in.Values[name]) + "\n"
			}
		}
		b.WriteString(raw)
	}
	if len(want) > 0 && b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
		b.WriteByte('\n')
	}
	for _, name := range slices.Sorted(maps.Values(want)) {
		b.WriteString(name + " = " + strings.TrimSpace(in.Values[name]) + "\n")
	}
	return b.String()
}

// sysctlFile is one of the files that a start reads.
type sysctlFile struct {
	path, text string
	last       bool // read after those of the directories, whatever its name
}

// sysctlDirs are where the files are; the first that has a name hides it in the
// others.
var sysctlDirs = []string{"/etc/sysctl.d", "/run/sysctl.d", "/usr/local/lib/sysctl.d", "/usr/lib/sysctl.d", "/lib/sysctl.d"}

// overruled fails if a file that is read after ours gives a parameter another
// value: that one would win at the next start.
func overruled(ours string, files []sysctlFile, in sysctlIn) error {
	files = slices.Clone(files)
	slices.SortStableFunc(files, func(a, b sysctlFile) int {
		if a.last != b.last {
			return map[bool]int{true: 1, false: -1}[a.last]
		}
		return cmp.Or(strings.Compare(path.Base(a.path), path.Base(b.path)),
			slices.Index(sysctlDirs, path.Dir(a.path))-slices.Index(sysctlDirs, path.Dir(b.path)))
	})
	type setting struct{ value, file string }
	final := map[string]setting{}
	previous := ""
	for _, f := range files {
		name := path.Base(f.path)
		hidden := !f.last && name == previous
		previous = name
		if hidden || !f.last && name <= path.Base(ours) {
			continue
		}
		for line := range strings.Lines(f.text) {
			if key, value, ok := parseSysctl(line); ok {
				final[key] = setting{value, f.path}
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(in.Values)) {
		if f, ok := final[sysctlKey(name)]; ok && !sysctlSame(f.value, in.Values[name]) {
			return sdk.Errorf("precondition", "%s is read after %s, and sets %s to %s: change it there, or give a file whose name comes later", f.file, ours, name, f.value)
		}
	}
	return nil
}

// systemSysctl plans system.sysctl. The kernel gets the values first, so that
// the file never has one that it refuses.
func systemSysctl(ctx sdk.Ctx, h sdk.Host, in sysctlIn) (p sdk.Plan[sysctlOut], _ func(*sysctlOut) error, err error) {
	names, err := checkSysctl(in)
	if err != nil {
		return p, nil, err
	}
	keys := slices.Sorted(maps.Keys(names))
	args := []string{"look", in.File}
	if in.Live {
		args = append(args, keys...)
	}
	o, err := do(ctx, h, sdk.Script{Name: "sysctl", Args: args})
	if err != nil {
		return p, nil, err
	}
	p.Out.Path = o.Get("path")
	var files []sysctlFile
	set := []string{"set", in.File}
	for _, r := range o.Records {
		first, rest, _ := strings.Cut(string(r.Value), "\n")
		switch r.Key {
		case "file", "last":
			files = append(files, sysctlFile{first, rest, r.Key == "last"})
			continue
		case "now":
		default:
			continue
		}
		name, want := names[first], ""
		if name == "" {
			continue
		}
		want = strings.TrimSpace(in.Values[name])
		state, now, _ := strings.Cut(rest, "\n")
		switch {
		case state == "hidden":
			return p, nil, sdk.Errorf("unsupported", "%s cannot be read, so that nobody can tell whether it is set", name)
		case state != "absent" && sysctlSame(now, want):
			continue
		case state == "absent":
			now = "(not there)"
		case state == "fixed" && o.Get("uid") == "0":
			return p, nil, sdk.Errorf("unsupported", "%s is %s and cannot be changed here: the kernel does not allow it, or this is a container, whose kernel belongs to its host. live = False writes the file only", name, strings.Join(strings.Fields(now), " "))
		}
		p.Diff += fmt.Sprintf("%s: %s -> %s\n", name, strings.Join(strings.Fields(now), " "), want)
		set = append(set, first, want)
	}
	if err := overruled(p.Out.Path, files, in); err != nil {
		return p, nil, err
	}
	plan := func() (sdk.Plan[fileOut], func(*fileOut) error, error) {
		return edit(ctx, h, sdk.Path(p.Out.Path), true, "", "", "", nil, func(s string) (string, error) { return editSysctl(s, in), nil })
	}
	kept, keep, err := plan()
	if err != nil {
		return p, nil, err
	}
	p.Diff += kept.Diff
	p.Changed = kept.Changed || len(set) > 2
	if p.Changed && o.Get("uid") != "0" {
		return p, nil, sdk.Errorf("permission", "setting kernel parameters needs root, and this is %s: pass _become = True", o.Get("user"))
	}
	return p, func(*sysctlOut) error {
		if len(set) > 2 {
			if _, err := do(ctx, h, sdk.Script{Name: "sysctl", Args: set}); err != nil {
				return err
			}
		}
		if !kept.Changed {
			return nil
		}
		if o.Get("directory") == "missing" { // a small system with systemd may not have it
			if _, err := do(ctx, h, sdk.Script{Name: "sysctl", Args: []string{"directory", in.File}}); err != nil {
				return err
			}
			if _, keep, err = plan(); err != nil {
				return err
			}
		}
		return keep(nil)
	}, nil
}

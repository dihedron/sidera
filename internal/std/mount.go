package std

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/dihedron/sidera/pkg/sdk"
)

type mountIn struct {
	Path    sdk.Path `sidera:"path,required" doc:"the directory where it is mounted; \"none\" for swap"`
	Src     string   `sidera:"src" doc:"what is mounted, as fstab has it: \"UUID=...\", a device, \"server:/path\"; needed for mounted and configured"`
	FSType  string   `sidera:"fstype" doc:"the kind of file system, such as \"ext4\"; needed for mounted and configured"`
	Options []string `sidera:"options" doc:"options, such as [\"noatime\", \"nofail\"] (default: those of the system)"`
	State   string   `sidera:"state,enum=mounted|configured|unmounted|absent,default=mounted" doc:"mounted: now and at each start; configured: the line in fstab only; unmounted: not now, and the line stays; absent: neither"`
	Cover   bool     `sidera:"cover" doc:"mount on a directory that is not empty, and hide what is in it"`
}

const fstab = "/etc/fstab"

// fstabEntry is a line of fstab.
type fstabEntry struct {
	src, path, fstype, options string
	rest                       []string // how to dump and check it, and what follows
}

var (
	fstabEscape   = strings.NewReplacer(`\`, `\134`, " ", `\040`, "\t", `\011`)
	fstabUnescape = strings.NewReplacer(`\134`, `\`, `\040`, " ", `\011`, "\t", `\012`, "\n", `\043`, "#")
	fstypePattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)
)

// parseFstab reads a line; nil if it mounts nothing.
func parseFstab(line string) *fstabEntry {
	// a blank of Unicode is part of a name, so not strings.Fields
	w := strings.FieldsFunc(line, func(r rune) bool { return strings.ContainsRune(" \t\r\n", r) })
	if len(w) < 3 || w[0][0] == '#' {
		return nil
	}
	e := &fstabEntry{src: fstabUnescape.Replace(w[0]), path: fstabUnescape.Replace(w[1]), fstype: w[2]}
	if len(w) > 3 {
		e.options, e.rest = w[3], w[4:]
	}
	return e
}

// String is the line, without its end.
func (e *fstabEntry) String() string {
	rest := e.rest
	if len(rest) == 0 {
		rest = []string{"0", "0"}
	}
	return strings.Join(append([]string{fstabEscape.Replace(e.src), fstabEscape.Replace(e.path), e.fstype, e.options}, rest...), " ")
}

// editFstab gives the text of fstab with the line of want in the place of the
// one with the same path, or without that one if want is nil; and the line that
// was there. All others stay as they are. Two lines for a path are refused:
// both are mounted, one over the other, and only a person knows which is meant.
func editFstab(s, at string, want *fstabEntry) (string, *fstabEntry, error) {
	var have *fstabEntry
	var b strings.Builder
	for raw := range strings.Lines(s) {
		e := parseFstab(raw)
		if e == nil || path.Clean(e.path) != at {
			b.WriteString(raw)
			continue
		}
		if have != nil {
			return "", nil, sdk.Errorf("precondition", "%s has two lines for %s: take one out by hand", fstab, at)
		}
		have = e
		switch {
		case want == nil:
		case e.src == want.src && e.fstype == want.fstype && e.options == want.options:
			b.WriteString(raw)
		default:
			now := *want
			now.rest = e.rest
			b.WriteString(now.String() + "\n")
		}
	}
	if want != nil && have == nil {
		if b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
			b.WriteByte('\n')
		}
		b.WriteString(want.String() + "\n")
	}
	return b.String(), have, nil
}

// checkMount refuses what is no line of fstab, and what must not be in one. It
// gives the path without what does not matter in it.
func checkMount(in mountIn) (string, error) {
	if err := absolute(in.Path); err != nil {
		return "", err
	}
	at := path.Clean(string(in.Path))
	control := func(r rune) bool { return r < ' ' && r != '\t' || r == 0x7f }
	if strings.ContainsFunc(at, control) || strings.Contains(at, "#") {
		return "", invalid("path %q: it cannot be in %s", at, fstab)
	}
	if in.State == "unmounted" || in.State == "absent" {
		switch at {
		case "/", "/usr", "/var", "/etc", "/boot", "/dev", "/proc", "/sys", "/run":
			return "", invalid("%s belongs to the system, which does not work without it: it cannot be %s", at, in.State)
		}
		return at, nil
	}
	switch {
	case in.Src == "" || in.FSType == "":
		return "", invalid("src and fstype are needed, unless the state is unmounted or absent")
	case strings.ContainsFunc(in.Src, control) || strings.ContainsAny(in.Src[:1], "-#"):
		return "", invalid("src %q: it is nothing to mount", in.Src)
	case !fstypePattern.MatchString(in.FSType):
		return "", invalid("fstype %q: it is no kind of file system", in.FSType)
	case in.FSType == "swap":
		return "", invalid("swap is not mounted at a path: pass path = \"none\"")
	}
	for _, o := range in.Options {
		name, _, _ := strings.Cut(strings.ToLower(o), "=")
		switch {
		case name == "pass" || name == "password" || name == "password2":
			return "", invalid("a password in the options: every account can read %s. Give a file that only root can read, as with credentials=FILE of cifs", fstab)
		case o == "" || strings.ContainsAny(o, ", #\\") || strings.ContainsFunc(o, func(r rune) bool { return r < ' ' || r == 0x7f }):
			return "", invalid("options: %q is not one option", o)
		case o == "remount":
			return "", invalid("options: remount is no option of a file system; sidera mounts it again when they change")
		}
	}
	return at, nil
}

// mounted is what is mounted at a path, the topmost if there are several.
type mounted struct {
	src     string
	options []string // with ro for one that is read only, for whatever reason
	same    bool     // it is the src that the course names
}

// readMount reads what mount.sh reports: a line of /proc/self/mountinfo, or on
// the BSDs all that mount says. It is nil if nothing is mounted there.
func readMount(o *sdk.Output, at string) *mounted {
	m := &mounted{same: o.Get("same") == "1"}
	if o.Get("os") == "Linux" {
		line, super, ok := strings.Cut(o.Get("mount"), " - ")
		w, s := strings.Fields(line), strings.Fields(super)
		if !ok || len(w) < 6 || len(s) < 2 {
			return nil
		}
		m.src = fstabUnescape.Replace(s[1])
		m.options = strings.Split(w[5], ",")
		if len(s) > 2 && slices.Contains(strings.Split(s[2], ","), "ro") {
			m.options = append(m.options, "ro")
		}
		return m
	}
	for l := range strings.SplitSeq(o.Get("mount"), "\n") {
		src, rest, ok := strings.Cut(strings.TrimSpace(l), " on "+at+" ")
		if _, in, list := strings.Cut(rest, "("); ok && list {
			m.src = src
			m.options = strings.Split(strings.ReplaceAll(strings.TrimSuffix(in, ")"), "read-only", "ro"), ", ")
		}
	}
	if m.src == "" {
		return nil
	}
	return m
}

// opposite of the options that every file system has.
var opposite = map[string]string{"ro": "rw", "nodev": "dev", "nosuid": "suid", "noexec": "exec", "noatime": "relatime"}

// flags are those of the options that can be compared with what is mounted:
// true for one that must be there, false for one that must not.
func flags(options []string) map[string]bool {
	out := map[string]bool{}
	for _, o := range options {
		switch o {
		case "user", "users":
			out["nodev"], out["nosuid"], out["noexec"] = true, true, true
		case "owner", "group":
			out["nodev"], out["nosuid"] = true, true
		}
		for no, yes := range opposite {
			switch o {
			case no:
				out[no] = true
			case yes:
				out[no] = false
			}
		}
	}
	return out
}

// lacks names the options that it was to have and has not.
func (m *mounted) lacks(options []string) []string {
	var out []string
	for no, want := range flags(options) {
		switch have := slices.Contains(m.options, no); {
		case want && !have:
			out = append(out, no)
		case !want && have:
			out = append(out, opposite[no])
		}
	}
	slices.Sort(out)
	return out
}

// live are the options without those that only fstab knows: whether it is
// mounted at the start, and what systemd makes of it.
func live(options []string) []string {
	return slices.DeleteFunc(slices.Clone(options), func(o string) bool {
		switch o {
		case "", "auto", "noauto", "nofail", "failok", "late", "_netdev":
			return true
		}
		return strings.HasPrefix(o, "x-") || strings.HasPrefix(o, "comment=")
	})
}

// again are the options to mount m again with: what it has and must no longer
// have is said too, as not every system takes it away by itself.
func (m *mounted) again(options []string, linux bool) string {
	want := flags(options)
	out := []string{}
	for no, yes := range opposite {
		if _, said := want[no]; said || !slices.Contains(m.options, no) {
			continue
		}
		if no == "noatime" && (slices.Contains(options, "strictatime") || slices.Contains(options, "lazytime")) {
			continue
		}
		if no == "noatime" && !linux {
			yes = "atime"
		}
		out = append(out, yes)
	}
	slices.Sort(out)
	return strings.Join(append(out, options...), ",")
}

// systemMount plans system.mount. A file system is mounted before its line is
// written, and unmounted before it is removed, so that fstab has no line that
// does not work. With "configured" only findmnt can judge it.
func systemMount(ctx sdk.Ctx, h sdk.Host, in mountIn) (p sdk.Plan[pathOut], _ func(*pathOut) error, err error) {
	if in.FSType == "swap" && in.Path == "none" {
		return systemSwap(ctx, h, in)
	}
	at, err := checkMount(in)
	if err != nil {
		return p, nil, err
	}
	p.Out.Path = at
	bind := flag(slices.Contains(in.Options, "bind") || slices.Contains(in.Options, "rbind"))
	run := func(action string, args ...string) (*sdk.Output, error) {
		return do(ctx, h, sdk.Script{Name: "mount", Args: append([]string{action, at}, args...)})
	}
	look := func() (*sdk.Output, *mounted, error) {
		o, err := run("look", fstabEscape.Replace(at), in.Src, bind)
		if err != nil {
			return nil, nil, err
		}
		return o, readMount(o, at), nil
	}
	o, on, err := look()
	if err != nil {
		return p, nil, err
	}
	linux := o.Get("os") == "Linux"
	if !linux && strings.ContainsAny(at+in.Src, " \t\\") {
		return p, nil, sdk.Errorf("unsupported", "the %s of the BSDs takes no blanks in names", fstab)
	}

	keep := in.State == "mounted" || in.State == "configured"
	options := slices.Clone(in.Options)
	switch {
	case linux && len(options) == 0:
		options = []string{"defaults"}
	case !linux && !slices.ContainsFunc(options, func(o string) bool { return o == "rw" || o == "ro" || o == "rq" }):
		options = append([]string{"rw"}, options...) // without one of them the line does not count
	}
	want := &fstabEntry{src: in.Src, path: at, fstype: in.FSType, options: strings.Join(options, ",")}
	var line *fstabEntry
	kept, write, err := edit(ctx, h, fstab, true, "", "", "", nil, func(s string) (out string, err error) {
		switch {
		case keep:
			out, line, err = editFstab(s, at, want)
		case in.State == "absent":
			out, line, err = editFstab(s, at, nil)
		default:
			out = s
		}
		return out, err
	})
	if err != nil {
		return p, nil, err
	}

	action := ""
	switch {
	case in.State == "configured":
		if kept.Changed {
			action = "verify"
		}
	case !keep:
		if on != nil {
			action = "unmount"
			p.Diff = fmt.Sprintf("%s: unmounted, was %s\n", at, on.src)
		}
	case on == nil:
		action = "mount"
		switch kind := o.Get("kind"); {
		case kind == "other":
			return p, nil, sdk.Errorf("precondition", "%s is not a directory, or is reached through a symbolic link: name the directory itself", at)
		case kind == "full" && !in.Cover:
			return p, nil, sdk.Errorf("precondition", "%s is not empty, and mounting there hides what is in it: move it away, or pass cover = True", at)
		}
		p.Diff = fmt.Sprintf("%s: mounted, %s (%s, %s)\n", at, in.Src, in.FSType, want.options)
	// the BSDs do not say what a label or a DUID stands for: go by the line
	case !on.same && (linux || line == nil || line.src != in.Src):
		return p, nil, sdk.Errorf("precondition", "%s is mounted at %s, not %s: unmount it first, with state = \"unmounted\"", on.src, at, in.Src)
	default:
		before := []string{"defaults"}
		if line != nil {
			before = strings.Split(line.options, ",")
		}
		if lacks := on.lacks(live(options)); len(lacks) > 0 || !slices.Equal(live(before), live(options)) {
			action = "remount"
			p.Diff = fmt.Sprintf("%s: mounted again, with %s\n", at, want.options)
		}
	}
	p.Diff += kept.Diff
	p.Changed = kept.Changed || action != ""
	if p.Changed && o.Get("uid") != "0" {
		return p, nil, sdk.Errorf("permission", "mounting needs root, and this is %s: pass _become = True", o.Get("user"))
	}

	// mount does it, and looks whether it holds: BusyBox does not make a bind
	// mount read only in one step.
	mount := func() error {
		if action == "mount" {
			if _, err := run("mount", in.Src, in.FSType, strings.Join(live(options), ",")); err != nil {
				return err
			}
		}
		for tries := 0; ; tries++ {
			_, now, err := look()
			if err != nil {
				return err
			}
			if now == nil {
				return sdk.Errorf("error", "%s was mounted at %s, and is not there any more: see the log of the host", in.Src, at)
			}
			lacks := now.lacks(live(options))
			if (action == "mount" || tries > 0) && len(lacks) == 0 {
				return nil
			}
			if tries > 0 {
				return sdk.Errorf("unsupported", "%s at %s does not take the option %s", in.Src, at, strings.Join(lacks, ", "))
			}
			if _, err := run("remount", in.Src, in.FSType, now.again(live(options), linux)); err != nil {
				return err
			}
		}
	}
	return p, func(*pathOut) error {
		var err error
		switch action {
		case "mount", "remount":
			err = mount()
		case "unmount":
			_, err = run("unmount")
		case "verify":
			_, err = run("verify", want.String(), flag(slices.Contains(options, "nofail") || slices.Contains(options, "noauto")))
		}
		if err == nil && kept.Changed {
			if err = write(nil); err == nil {
				_, err = run("reload")
				return err
			}
		}
		if err != nil && action == "mount" {
			if _, undo := run("unmount"); undo != nil {
				return fmt.Errorf("%w; it stays mounted: %w", err, undo)
			}
		}
		return err
	}, nil
}

// editSwap is editFstab for a line of swap, which has no path: src tells it.
func editSwap(s string, src string, want *fstabEntry) string {
	var b strings.Builder
	found := false
	for raw := range strings.Lines(s) {
		e := parseFstab(raw)
		switch {
		case e == nil || e.fstype != "swap" || e.src != src:
			b.WriteString(raw)
		case want == nil || found:
		case e.options == want.options:
			found = true
			b.WriteString(raw)
		default:
			found = true
			now := *want
			now.rest = e.rest
			b.WriteString(now.String() + "\n")
		}
	}
	if want != nil && !found {
		if b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
			b.WriteByte('\n')
		}
		b.WriteString(want.String() + "\n")
	}
	return b.String()
}

// systemSwap is system.mount for swap: used now and at each start, or not. As with a
// file system, a line is written only after it has worked.
func systemSwap(ctx sdk.Ctx, h sdk.Host, in mountIn) (p sdk.Plan[pathOut], _ func(*pathOut) error, err error) {
	check := in
	check.Path, check.FSType, check.State = "/none", "ext4", "configured"
	if _, err := checkMount(check); err != nil {
		return p, nil, err
	}
	p.Out.Path = "none"
	run := func(action string, args ...string) (*sdk.Output, error) {
		return do(ctx, h, sdk.Script{Name: "swap", Text: text("disk", "swap"), Args: append([]string{action, in.Src}, args...)})
	}
	o, err := run("look")
	if err != nil {
		return p, nil, err
	}
	keep := in.State == "mounted" || in.State == "configured"
	options := strings.Join(in.Options, ",")
	if options == "" {
		options = "sw"
	}
	kept, write, err := edit(ctx, h, fstab, true, "", "", "", nil, func(s string) (string, error) {
		switch {
		case keep:
			return editSwap(s, in.Src, &fstabEntry{src: in.Src, path: "none", fstype: "swap", options: options}), nil
		case in.State == "absent":
			return editSwap(s, in.Src, nil), nil
		}
		return s, nil
	})
	if err != nil {
		return p, nil, err
	}
	action := ""
	switch on := o.Get("on") == "1"; {
	case in.State == "mounted" && !on:
		action = "on"
		p.Diff = fmt.Sprintf("%s: used as swap\n", in.Src)
	case !keep && on:
		action = "off"
		p.Diff = fmt.Sprintf("%s: no longer used as swap\n", in.Src)
	}
	p.Diff += kept.Diff
	p.Changed = kept.Changed || action != ""
	if p.Changed && o.Get("uid") != "0" {
		return p, nil, sdk.Errorf("permission", "swap needs root, and this is %s: pass _become = True", o.Get("user"))
	}
	return p, func(*pathOut) error {
		if action != "" {
			if _, err := run(action, strings.Join(live(in.Options), ",")); err != nil {
				return err
			}
		}
		if kept.Changed {
			if err := write(nil); err != nil {
				return err
			}
			_, err := run("reload")
			return err
		}
		return nil
	}, nil
}

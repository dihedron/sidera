package std

import (
	"strings"
	"testing"

	"github.com/dihedron/sidera/pkg/sdk"
)

func TestEditSysctl(t *testing.T) {
	rest := "# mine\n\n; old\n-kernel.x = 1\nnet.*.y = 2\nnonsense\n"
	for name, x := range map[string]struct {
		old    string
		values map[string]string
		absent []string
		want   string
	}{
		"a new file":      {"", map[string]string{"vm.b": "2", "vm.a": " 1 "}, nil, "vm.a = 1\nvm.b = 2\n"},
		"no line break":   {rest + "vm.a=1", map[string]string{"vm.b": "2"}, nil, rest + "vm.a=1\nvm.b = 2\n"},
		"there":           {rest + "vm.a=4  5\t6\r\n", map[string]string{"vm.a": "4 5 6"}, nil, rest + "vm.a=4  5\t6\r\n"},
		"the other way":   {"net/ipv4/x = 1\n", map[string]string{"net.ipv4.x": "1"}, nil, "net/ipv4/x = 1\n"},
		"a dot in a name": {"net.a.eth0/1.x = 1\nnet.a.eth0.1.x = 1\n", map[string]string{"net/a/eth0.1/x": "2"}, nil, "net/a/eth0.1/x = 2\nnet.a.eth0.1.x = 1\n"},
		"another value":   {"-vm.a = 1\n" + rest, map[string]string{"vm.a": "2"}, nil, "vm.a = 2\n" + rest},
		"a second line":   {"vm.a = 1\nvm.b = 1\nvm.a = 2\n", map[string]string{"vm.a": "1"}, nil, "vm.a = 1\nvm.b = 1\n"},
		"absent":          {rest + "vm.a = 1\nvm.b = 1\nvm/a = 2", nil, []string{"vm.a"}, rest + "vm.b = 1\n"},
		"not a pattern":   {"net.*.y = 2\n", nil, []string{"net.a.y"}, "net.*.y = 2\n"},
	} {
		in := sysctlIn{Values: x.values, Absent: x.absent, File: "x.conf"}
		if _, err := checkSysctl(in); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got := editSysctl(x.old, in)
		if got != x.want {
			t.Errorf("%s:\ngot  %q\nwant %q", name, got, x.want)
		}
		if again := editSysctl(got, in); again != got {
			t.Errorf("%s, again: %q", name, again)
		}
	}
}

func TestCheckSysctl(t *testing.T) {
	for name, in := range map[string]sysctlIn{
		"a path":        {File: "../x.conf"},
		"hidden":        {File: ".conf"},
		"another end":   {File: "90-x"},
		"no name":       {Values: map[string]string{"": "1"}},
		"up":            {Values: map[string]string{"../../etc/passwd": "1"}},
		"up inside":     {Values: map[string]string{"vm/../../x": "1"}},
		"up, with dots": {Values: map[string]string{"vm.//.x": "1"}},
		"a pattern":     {Values: map[string]string{"net.*.x": "1"}},
		"an option":     {Values: map[string]string{"-w": "1"}},
		"two lines":     {Values: map[string]string{"vm.a": "1\nvm.b = 2"}},
		"empty":         {Values: map[string]string{"vm.a": " "}},
		"two spellings": {Values: map[string]string{"vm.a": "1", "vm/a": "1"}},
		"in and out":    {Values: map[string]string{"vm.a": "1"}, Absent: []string{"vm.a"}},
	} {
		if in.File == "" {
			in.File = "x.conf"
		}
		if names, err := checkSysctl(in); err == nil {
			t.Errorf("%s: %v", name, names)
		}
	}
}

func TestOverruled(t *testing.T) {
	in := sysctlIn{Values: map[string]string{"vm.a": "1"}}
	file := func(path, text string) sysctlFile { return sysctlFile{path: path, text: text} }
	for name, x := range map[string]struct {
		files []sysctlFile
		want  string // the file that wins
	}{
		"earlier":       {[]sysctlFile{file("/usr/lib/sysctl.d/50-a.conf", "vm.a = 2")}, ""},
		"later":         {[]sysctlFile{file("/usr/lib/sysctl.d/99-a.conf", "vm.a = 2")}, "/usr/lib/sysctl.d/99-a.conf"},
		"the same":      {[]sysctlFile{file("/etc/sysctl.d/99-a.conf", "vm/a=1")}, ""},
		"right at last": {[]sysctlFile{file("/etc/sysctl.d/99-b.conf", "vm.a=1"), file("/etc/sysctl.d/99-a.conf", "vm.a=2")}, ""},
		"hidden":        {[]sysctlFile{file("/usr/lib/sysctl.d/99-a.conf", "vm.a = 2"), file("/etc/sysctl.d/99-a.conf", "")}, ""},
		"hidden, ours":  {[]sysctlFile{file("/usr/lib/sysctl.d/90-x.conf", "vm.a = 2")}, ""},
		"a pattern":     {[]sysctlFile{file("/etc/sysctl.d/99-a.conf", "vm.* = 2")}, ""},
		"the last":      {[]sysctlFile{{"/etc/sysctl.conf", "vm.a = 2", true}, file("/etc/sysctl.d/99-b.conf", "vm.a=1")}, "/etc/sysctl.conf"},
	} {
		err := overruled("/etc/sysctl.d/90-x.conf", x.files, in)
		if (err == nil) != (x.want == "") || err != nil && !strings.Contains(err.Error(), x.want+" is read after") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// FuzzEditSysctl gives files that a host may have.
func FuzzEditSysctl(f *testing.F) {
	f.Add("# x\r\nvm.a = 2\nvm/a=3", "1")
	f.Add("-vm.a=1\nvm.b", "4 5")
	f.Fuzz(func(t *testing.T, old, value string) {
		in := sysctlIn{Values: map[string]string{"vm.a": value}, Absent: []string{"vm.b"}, File: "x.conf"}
		if _, err := checkSysctl(in); err != nil {
			t.Skip()
		}
		now := editSysctl(old, in)
		if again := editSysctl(now, in); again != now {
			t.Fatalf("%q, then %q", now, again)
		}
		n := 0
		for line := range strings.Lines(now) {
			switch key, v, ok := parseSysctl(line); {
			case ok && key == "vm/b":
				t.Fatalf("still there: %q", now)
			case ok && key == "vm/a":
				if n++; !sysctlSame(v, value) {
					t.Fatalf("%q: %q", v, now)
				}
			case !strings.Contains(old, strings.TrimSuffix(line, "\n")):
				t.Fatalf("%q was not there", line)
			}
		}
		if n != 1 {
			t.Fatalf("it is there %d times: %q", n, now)
		}
	})
}

func TestEditFstab(t *testing.T) {
	rest := "# mine\nUUID=1 / ext4 defaults 0 1\n\n/dev/sdb2 none swap sw 0 0\n"
	entry := &fstabEntry{src: "UUID=2", path: "/srv/a b", fstype: "ext4", options: "noatime"}
	line := `UUID=2 /srv/a\040b ext4 noatime`
	for name, x := range map[string]struct {
		old    string
		want   *fstabEntry
		result string // empty: refused
	}{
		"a new line":        {rest, entry, rest + line + " 0 0\n"},
		"no line break":     {"UUID=1 / ext4 defaults 0 1", entry, "UUID=1 / ext4 defaults 0 1\n" + line + " 0 0\n"},
		"there":             {"UUID=2\t/srv/a\\040b/  ext4\tnoatime\t0 2 # x\n" + rest, entry, "UUID=2\t/srv/a\\040b/  ext4\tnoatime\t0 2 # x\n" + rest},
		"other options":     {"UUID=2\t/srv/a\\040b\text4\tro\t0 2\n" + rest, entry, line + " 0 2\n" + rest},
		"another device":    {rest + `/dev/sdc /srv/a\040b xfs`, entry, rest + line + " 0 0\n"},
		"commented out":     {"#" + line + "\n", entry, "#" + line + "\n" + line + " 0 0\n"},
		"absent":            {line + " 0 0\n" + rest, nil, rest},
		"absent already":    {rest, nil, rest},
		"two for the path":  {line + "\n" + line + "\n", entry, ""},
		"two, to be absent": {line + "\n" + line + "\n", nil, ""},
	} {
		got, _, err := editFstab(x.old, "/srv/a b", x.want)
		if got != x.result || (err != nil) != (x.result == "") {
			t.Errorf("%s:\ngot  %q, %v\nwant %q", name, got, err, x.result)
		}
		if again, _, _ := editFstab(got, "/srv/a b", x.want); err == nil && again != got {
			t.Errorf("%s, again: %q", name, again)
		}
	}
}

func TestCheckMount(t *testing.T) {
	good := func(change func(*mountIn)) mountIn {
		in := mountIn{Path: "/srv/a", Src: "UUID=1", FSType: "ext4", State: "mounted"}
		change(&in)
		return in
	}
	if at, err := checkMount(good(func(in *mountIn) { in.Path = "/srv//a/"; in.Options = []string{"uid=1", "x-systemd.device-timeout=5"} })); err != nil || at != "/srv/a" {
		t.Errorf("%q, %v", at, err)
	}
	for name, in := range map[string]mountIn{
		"relative":       good(func(in *mountIn) { in.Path = "srv" }),
		"two lines":      good(func(in *mountIn) { in.Path = "/srv/a\nb" }),
		"no src":         good(func(in *mountIn) { in.Src = "" }),
		"an option":      good(func(in *mountIn) { in.Src = "--bind" }),
		"src, two lines": good(func(in *mountIn) { in.Src = "a\nb" }),
		"no type":        good(func(in *mountIn) { in.FSType = "" }),
		"a type":         good(func(in *mountIn) { in.FSType = "ext4 rw" }),
		"swap":           good(func(in *mountIn) { in.FSType = "swap" }),
		"two options":    good(func(in *mountIn) { in.Options = []string{"ro,nodev"} }),
		"a blank":        good(func(in *mountIn) { in.Options = []string{"ro 0"} }),
		"remount":        good(func(in *mountIn) { in.Options = []string{"remount"} }),
		"password":       good(func(in *mountIn) { in.Options = []string{"Password=hush"} }),
		"pass":           good(func(in *mountIn) { in.Options = []string{"pass=hush"} }),
		"the root":       good(func(in *mountIn) { in.Path, in.State = "/usr/..", "unmounted" }),
		"the system":     good(func(in *mountIn) { in.Path, in.State = "/var/", "absent" }),
	} {
		if at, err := checkMount(in); err == nil {
			t.Errorf("%s: %q", name, at)
		} else if strings.Contains(err.Error(), "hush") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestReadMount(t *testing.T) {
	out := func(os, mount string) *sdk.Output {
		return &sdk.Output{Records: []sdk.Record{{Type: "out", Key: "os", Value: []byte(os)}, {Type: "out", Key: "mount", Value: []byte(mount)}}}
	}
	for name, x := range map[string]struct{ os, text, src, options string }{
		"Linux":     {"Linux", `36 35 98:0 / /srv/a rw,nodev,noatime shared:1 - ext4 /dev/my\040disk rw,errors=continue`, "/dev/my disk", "rw,nodev,noatime"},
		"read only": {"Linux", `36 35 98:0 / /srv/a rw,relatime - iso9660 /dev/sr0 ro`, "/dev/sr0", "rw,relatime,ro"},
		"nothing":   {"Linux", "", "", ""},
		"FreeBSD":   {"FreeBSD", "/dev/ada0p2 on / (ufs, local)\ntmpfs on /srv/a (tmpfs, local, nosuid, read-only)\ntmpfs on /srv/ab (tmpfs)", "tmpfs", "tmpfs,local,nosuid,ro"},
		"OpenBSD":   {"OpenBSD", "/dev/sd0a on / type ffs (local)\n/dev/sd1a on /srv/a type ffs (local, nodev)", "/dev/sd1a", "local,nodev"},
		"another":   {"NetBSD", "/dev/wd0a on / type ffs (local)", "", ""},
	} {
		m := readMount(out(x.os, x.text), "/srv/a")
		if m == nil {
			m = &mounted{}
		}
		if m.src != x.src || strings.Join(m.options, ",") != x.options {
			t.Errorf("%s: %+v", name, m)
		}
	}
}

func TestMountOptions(t *testing.T) {
	m := &mounted{options: strings.Split("rw,nodev,noatime", ",")}
	for options, want := range map[string]string{
		"defaults": "", "nodev,noatime": "", "nosuid,nodev": "nosuid", "ro": "ro", "rw,dev": "dev", "users": "noexec,nosuid", "relatime,ro,rw": "relatime",
	} {
		if got := strings.Join(m.lacks(strings.Split(options, ",")), ","); got != want {
			t.Errorf("%s: %q, want %q", options, got, want)
		}
	}
	if got := m.again([]string{"nosuid"}, true); got != "dev,relatime,nosuid" {
		t.Error(got)
	}
	if got := m.again([]string{"nodev"}, false); got != "atime,nodev" {
		t.Error(got)
	}
	if got := m.again([]string{"nodev", "strictatime"}, true); got != "nodev,strictatime" {
		t.Error(got)
	}
	if got := strings.Join(live([]string{"nofail", "x-systemd.automount", "ro", "_netdev", "X-mount.subdir=a"}), ","); got != "ro,X-mount.subdir=a" {
		t.Error(got)
	}
}

// FuzzEditFstab gives files that a host may have.
func FuzzEditFstab(f *testing.F) {
	f.Add("# x\r\nUUID=1 / ext4 defaults 0 1\nx /srv/a xfs\tro 0 0", "UUID=2", true)
	f.Add("x /srv/a/ xfs\n#", "//s/a b\\c", false)
	f.Add("", "0\u00a0", true) // no separator of fields
	f.Fuzz(func(t *testing.T, old, src string, keep bool) {
		at, err := checkMount(mountIn{Path: "/srv/a", Src: src, FSType: "ext4", State: "mounted"})
		if err != nil {
			t.Skip()
		}
		var want *fstabEntry
		if keep {
			want = &fstabEntry{src: src, path: at, fstype: "ext4", options: "defaults"}
		}
		now, _, err := editFstab(old, at, want)
		if err != nil {
			t.Skip()
		}
		if again, _, err := editFstab(now, at, want); err != nil || again != now {
			t.Fatalf("%q, then %q, %v", now, again, err)
		}
		n := 0
		for line := range strings.Lines(now) {
			if e := parseFstab(line); e != nil && strings.TrimRight(e.path, "/") == at {
				if n++; e.src != src {
					t.Fatalf("%q: %q", e.src, now)
				}
			} else if !strings.Contains(old, strings.TrimSuffix(line, "\n")) {
				t.Fatalf("%q was not there", line)
			}
		}
		if n != map[bool]int{true: 1}[keep] {
			t.Fatalf("it is there %d times: %q", n, now)
		}
	})
}

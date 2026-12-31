package std

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

func TestEditLine(t *testing.T) {
	for _, c := range []struct {
		name, text string
		in         lineIn
		want, err  string
	}{
		{"append", "a\n", lineIn{Line: "b"}, "a\nb\n", ""},
		{"append to nothing", "", lineIn{Line: "b"}, "b\n", ""},
		{"no newline at the end", "a", lineIn{Line: "b"}, "a\nb\n", ""},
		{"there", "a\nb", lineIn{Line: "b"}, "a\nb", ""},
		{"last match", "x1\nx2\ny\n", lineIn{Line: "z", Match: "^x"}, "x1\nz\ny\n", ""},
		{"match is the line", "z\nx\n", lineIn{Line: "x", Match: "^x"}, "z\nx\n", ""},
		{"no match, but there", "z\n", lineIn{Line: "z", Match: "^x"}, "z\n", ""},
		{"after", "a1\na2\nb\n", lineIn{Line: "n", After: "^a"}, "a1\na2\nn\nb\n", ""},
		{"after nothing", "b\n", lineIn{Line: "n", After: "^a"}, "b\nn\n", ""},
		{"absent", "a\nb\na\n", lineIn{Line: "a", State: "absent"}, "b\n", ""},
		{"absent by match", "a1\nb\na2", lineIn{Line: "", Match: "^a", State: "absent"}, "b\n", ""},
		{"absent already", "a", lineIn{Line: "b", State: "absent"}, "a", ""},
		{"two lines", "", lineIn{Line: "a\nb"}, "", "more than one line"},
		{"bad match", "", lineIn{Line: "a", Match: "("}, "", "match: "},
		{"bad after", "", lineIn{Line: "a", After: "("}, "", "after: "},
		{"before", "a\nb1\nc\nb2\n", lineIn{Line: "n", Before: "^b"}, "a\nn\nb1\nc\nb2\n", ""},
		{"before the first line", "b\n", lineIn{Line: "n", Before: "^b"}, "n\nb\n", ""},
		{"before nothing", "a\n", lineIn{Line: "n", Before: "^b"}, "a\nn\n", ""},
		{"before, but there", "b\nn\n", lineIn{Line: "n", Before: "^b"}, "b\nn\n", ""},
		{"match goes first", "b\nx1\n", lineIn{Line: "x2", Match: "^x", Before: "^b"}, "b\nx2\n", ""},
		{"bad before", "", lineIn{Line: "a", Before: "("}, "", "before: "},
		{"CRLF, there", "a\r\nb\r\n", lineIn{Line: "a"}, "a\r\nb\r\n", ""},
		{"CRLF, new", "a\r\nb", lineIn{Line: "c"}, "a\r\nb\r\nc\r\n", ""},
		{"CRLF, with its CR", "a\r\n", lineIn{Line: "b\r"}, "a\r\nb\r\n", ""},
		{"CRLF, match", "x1\r\nb\r\n", lineIn{Line: "x2", Match: "^x.$"}, "x2\r\nb\r\n", ""},
		{"CRLF, absent", "a\r\nb\r\n", lineIn{Line: "a", State: "absent"}, "b\r\n", ""},
		{"mixed ends stay", "a\r\nb\n", lineIn{Line: "c"}, "a\r\nb\nc\n", ""},
		{"both", "", lineIn{Line: "a", After: "a", Before: "b"}, "", "give one of them"},
	} {
		got, err := editLine(c.text, c.in)
		check(t, c.name, got, err, c.want, c.err)
	}
}

func check(t *testing.T, name, got string, err error, want, wantErr string) {
	t.Helper()
	if wantErr != "" {
		if err == nil || !strings.Contains(err.Error(), wantErr) {
			t.Errorf("%s: got %q, %v, want %s", name, got, err, wantErr)
		}
		return
	}
	if err != nil || got != want {
		t.Errorf("%s: got %q, %v, want %q", name, got, err, want)
	}
}

func TestEditBlock(t *testing.T) {
	const m = "# {mark}"
	for _, c := range []struct {
		name, text string
		in         blockIn
		want, err  string
	}{
		{"new", "a\n", blockIn{Block: "x\ny\n", Marker: m}, "a\n# BEGIN\nx\ny\n# END\n", ""},
		{"after", "a\nb\n", blockIn{Block: "x", Marker: m, After: "a"}, "a\n# BEGIN\nx\n# END\nb\n", ""},
		{"change", "a\n# BEGIN\nx\n# END\nb\n", blockIn{Block: "y", Marker: m}, "a\n# BEGIN\ny\n# END\nb\n", ""},
		{"same", "# BEGIN\nx\n# END", blockIn{Block: "x", Marker: m}, "# BEGIN\nx\n# END", ""},
		{"remove", "a\n# BEGIN\nx\n# END\nb\n", blockIn{Marker: m}, "a\nb\n", ""},
		{"nothing to remove", "a", blockIn{Marker: m}, "a", ""},
		{"damaged", "# BEGIN\nx\n", blockIn{Block: "x", Marker: m}, "", "damaged"},
		{"reversed", "# END\n# BEGIN\n", blockIn{Block: "x", Marker: m}, "", "damaged"},
		{"marker", "", blockIn{Block: "x", Marker: "#"}, "", "{mark}"},
		{"marker in the block", "", blockIn{Block: "# END", Marker: m}, "", "has the marker"},
		{"bad after", "", blockIn{Block: "x", Marker: m, After: "("}, "", "after: "},
		{"before", "a\nb\nb\n", blockIn{Block: "x", Marker: m, Before: "b"}, "a\n# BEGIN\nx\n# END\nb\nb\n", ""},
		{"twice", "# BEGIN\nx\n# END\n# BEGIN\nx\n# END\n", blockIn{Block: "y", Marker: m}, "", "more than once"},
		{"two ends", "# BEGIN\nx\n# END\n# END\n", blockIn{Marker: m}, "", "more than once"},
		{"CRLF", "a\r\n# BEGIN\r\nx\r\n# END\r\n", blockIn{Block: "y\r\nz\n", Marker: m}, "a\r\n# BEGIN\r\ny\r\nz\r\n# END\r\n", ""},
		{"both", "", blockIn{Block: "x", Marker: m, After: "a", Before: "b"}, "", "give one of them"},
	} {
		got, err := editBlock(c.text, c.in)
		check(t, c.name, got, err, c.want, c.err)
	}
}

func TestEditReplace(t *testing.T) {
	for _, c := range []struct {
		name, text string
		in         replaceIn
		want, err  string
	}{
		{"groups", "a=1\nb=2\n", replaceIn{Regex: `^b=(\d)$`, Repl: "c=$1$$"}, "a=1\nc=2$\n", ""},
		{"CRLF", "a=1\r\nb=2\r\n", replaceIn{Regex: `=(\d)$`, Repl: ":$1\n"}, "a:1\r\n\r\nb:2\r\n\r\n", ""},
		{"none", "a", replaceIn{Regex: "x", Repl: "y"}, "a", ""},
		{"grows", "a", replaceIn{Regex: "a", Repl: "aa"}, "", "its own replacement"},
		{"empty", "a", replaceIn{}, "", "no expression"},
		{"bad", "a", replaceIn{Regex: "("}, "", "regex: "},
	} {
		got, err := editReplace(c.text, c.in)
		check(t, c.name, got, err, c.want, c.err)
	}
}

// An edit made twice is an edit made once.
func FuzzEdit(f *testing.F) {
	f.Add("a\nb\n", "b", "^a", "", "")
	f.Add("# BEGIN\n# END", "x", "", "#", "")
	f.Add("a\nb\n", "n", "", "", "^b")
	f.Add("a\r\nb\r\n", "n\r", "", "", "^b")
	f.Fuzz(func(t *testing.T, text, line, match, after, before string) {
		twice := func(what string, edit func(string) (string, error)) {
			once, err := edit(text)
			if err != nil {
				return
			}
			if again, err := edit(once); err != nil || again != once {
				t.Errorf("%s: %q, then %q, %v", what, once, again, err)
			}
		}
		for _, state := range []string{"present", "absent"} {
			// a pattern that does not match the new line is the course's choice:
			// each run then moves on to the next line that matches
			if re, err := regexp.Compile("(?m)" + match); match != "" && (err != nil || !re.MatchString(line)) {
				continue
			}
			twice("line "+state, func(s string) (string, error) {
				return editLine(s, lineIn{Line: line, Match: match, After: after, Before: before, State: state})
			})
		}
		twice("block", func(s string) (string, error) {
			return editBlock(s, blockIn{Block: line, Marker: "# {mark}", After: after, Before: before})
		})
		twice("replace", func(s string) (string, error) { return editReplace(s, replaceIn{Regex: match, Repl: line}) })
	})
}

func TestDiff(t *testing.T) {
	long := func(change string) string {
		var b strings.Builder
		for i := range 30 {
			if i == 5 || i == 25 {
				b.WriteString(change)
			}
			b.WriteString(strings.Repeat("l", i) + "\n")
		}
		return b.String()
	}
	for _, c := range []struct{ name, a, b, want string }{
		{"same", "a", "a", ""},
		{"new", "", "a\n", "--- f\n+++ f\n@@ -0,0 +1,1 @@\n+a\n"},
		{"emptied", "a\n", "", "--- f\n+++ f\n@@ -1,1 +0,0 @@\n-a\n"},
		{"newline", "a", "a\n", "--- f\n+++ f\n@@ -1,1 +1,1 @@\n-a\n\\ No newline at end of file\n+a\n"},
		{"binary", "\xff", "a", "f: 1 bytes -> 1 bytes\n"},
	} {
		if got := diff("f", []byte(c.a), []byte(c.b)); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
	if got := diff("f", []byte(long("")), []byte(long("X\n"))); strings.Count(got, "@@ -") != 2 || !strings.Contains(got, "@@ -3,6 +3,7 @@") || !strings.Contains(got, "@@ -23,6 +24,7 @@") {
		t.Errorf("two hunks: %s", got)
	}
}

// What a diff says, done to the old content, gives the new one.
func FuzzDiff(f *testing.F) {
	f.Add("a\nb\nc\n", "a\nc\nd")
	f.Add("", "x")
	f.Add("1\n2\n3\n4\n5\n6\n7\n8\n9\n", "0\n2\n3\n4\n5\n6\n7\n8\n9\n9\n")
	f.Fuzz(func(t *testing.T, a, b string) {
		d := diff("f", []byte(a), []byte(b))
		if a == b || !printable([]byte(a)) || !printable([]byte(b)) || len(a) > maxDiff || len(b) > maxDiff {
			return
		}
		if got := patch(t, a, d); got != b {
			t.Errorf("%q to %q: the diff gives %q:\n%s", a, b, got, d)
		}
	})
}

func TestDiffPatch(t *testing.T) {
	big := strings.Repeat("x\n", 3000)
	for _, c := range [][2]string{{"a\nb\nc\n", "a\nc\nd"}, {"A\n" + big, big + "B"}, {strings.Repeat("a\n", 3000), strings.Repeat("b\n", 3000)}} {
		if got := patch(t, c[0], diff("f", []byte(c[0]), []byte(c[1]))); got != c[1] {
			t.Errorf("%.20q to %.20q: got %.20q", c[0], c[1], got)
		}
	}
}

func patch(t *testing.T, a, d string) string {
	t.Helper()
	old, out, at := lines(a), "", 0
	last := byte(0)
	for _, l := range lines(d)[2:] {
		op := l[0]
		if op == '\\' && last != '-' {
			out = strings.TrimSuffix(out, "\n")
		}
		last = op
		switch op {
		case '@':
			n := 0
			for _, c := range l[len("@@ -"):] {
				if c < '0' || c > '9' {
					break
				}
				n = n*10 + int(c-'0')
			}
			for at < n-1 {
				out += old[at]
				at++
			}
		case ' ':
			out += l[1:]
			at++
		case '-':
			if at >= len(old) || strings.TrimSuffix(old[at], "\n") != strings.TrimSuffix(l[1:], "\n") {
				t.Fatalf("line %d is not %q", at+1, l)
			}
			at++
		case '+':
			out += l[1:]
		}
	}
	return out + strings.Join(old[min(at, len(old)):], "")
}

func TestFactsParsing(t *testing.T) {
	answers := map[string]string{
		"uname":      "Linux\n6.1\nx86_64\nweb",
		"os_release": "ID=rocky\nID_LIKE=\"rhel centos fedora\"\nVERSION_ID='9.4'\nPRETTY_NAME=\"Rocky Linux\"\n",
		"cpus":       "4", "memory_kb": "2097152", "fqdn": "web.example.com",
		"addresses": "1: lo    inet 127.0.0.1/8 scope host\n2: eth0    inet 10.0.0.5/24 brd 10.0.0.255\n2: eth0: inet6 fe80::1/64\n0: en0 inet 10.1.1.1\n3: bad inet nonsense\nshort",
		"df":        "Filesystem 1024-blocks Used Available Capacity Mounted on\n/dev/sda1 100 40 60 40% /\n/dev/sdb1 10 4 6 40% /mnt/a b\nx y z a b c\n",
		"mounts":    "/dev/sda1 / ext4 rw,nosuid 0 0\n/dev/sdb1 /mnt/a\\040b xfs ro 0 0\n",
		"packages":  "bash 5.2-1\nbroken\n", "services": "sshd started\ncron stopped",
	}
	f := facts(subsets, func(k string) string { return answers[k] })
	if *f.OS != (osFacts{Family: "redhat", ID: "rocky", Version: "9.4", Name: "Rocky Linux", Kernel: "Linux", Release: "6.1", Arch: "x86_64", Hostname: "web"}) {
		t.Errorf("%+v", f.OS)
	}
	if *f.Hardware != (hardwareFacts{4, 2048}) || f.Net.FQDN != "web.example.com" {
		t.Errorf("%+v, %+v", f.Hardware, f.Net)
	}
	if a := f.Net.Addresses; len(a) != 3 || a[0] != (addressFacts{"eth0", "10.0.0.5", 24, "ipv4"}) || a[1] != (addressFacts{"eth0", "fe80::1", 64, "ipv6"}) || a[2] != (addressFacts{"en0", "10.1.1.1", 0, "ipv4"}) {
		t.Errorf("%+v", a)
	}
	if m := f.Mounts; fmt.Sprint(m) != "[{/ /dev/sda1 ext4 [rw nosuid] 100 60} {/mnt/a b /dev/sdb1 xfs [ro] 10 6}]" {
		t.Errorf("%+v", m)
	}
	for mount, want := range map[string]string{
		"/dev/sda1 on / (ufs, local, soft-updates)\n/dev/sdb1 on /mnt/a b (ufs, read-only, nosuid)":       "[{/ /dev/sda1 ufs [rw local soft-updates] 100 60} {/mnt/a b /dev/sdb1 ufs [ro nosuid] 10 6}]",
		"/dev/sda1 on / type ffs (local, nodev)\n/dev/sdb1 on /mnt/a b type ffs (read-only)\nnot a mount": "[{/ /dev/sda1 ffs [rw local nodev] 100 60} {/mnt/a b /dev/sdb1 ffs [ro] 10 6}]",
		"": "[{/ /dev/sda1  [] 100 60} {/mnt/a b /dev/sdb1  [] 10 6}]",
	} {
		if got := fmt.Sprint(mounts(answers["df"], "", mount)); got != want {
			t.Errorf("%s:\ngot  %s\nwant %s", mount, got, want)
		}
	}
	if len(f.Packages) != 1 || f.Packages["bash"] != "5.2-1" || f.Services["cron"] != "stopped" {
		t.Errorf("%v, %v", f.Packages, f.Services)
	}
	if o := osOf("FreeBSD\n15.2-RELEASE", ""); o.Family != "freebsd" || o.ID != "freebsd" || o.Version != "15.2" {
		t.Errorf("%+v", o)
	}
	if o := osOf("OpenBSD\n8.0", ""); o.Family != "openbsd" || o.Version != "8.0" {
		t.Errorf("%+v", o)
	}
	if o := osOf("Linux\n7.0", ""); o.Version != "" {
		t.Errorf("a kernel is not a version of Linux: %+v", o)
	}
}

func FuzzFacts(f *testing.F) {
	f.Add("Linux\n6\nx\nh", "ID=debian\n", "a b 1 2 3 4\n/d 1 2 3 4% /")
	f.Fuzz(func(_ *testing.T, a, b, c string) {
		facts(subsets, func(k string) string {
			switch len(k) % 3 {
			case 0:
				return a
			case 1:
				return b
			}
			return c
		})
		getent("passwd", a)
	})
}

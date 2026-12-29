package std

import (
	"bytes"
	"crypto/ed25519"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

// public is the line of a key that a number makes.
func public(t testing.TB, n byte) string {
	t.Helper()
	k, err := ssh.NewPublicKey(ed25519.NewKeyFromSeed(bytes.Repeat([]byte{n}, 32)).Public())
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))
}

func TestAuthorize(t *testing.T) {
	a, b, c := public(t, 1), public(t, 2), public(t, 3)
	rest := "# people\n\n  \tno key at all\r\n"
	for name, x := range map[string]struct {
		old               string
		keys              []string
		absent, exclusive bool
		want              string
		changes           int // lines of the diff
	}{
		"a new file":            {"", []string{a + " ann", b}, false, false, a + " ann\n" + b + "\n", 2},
		"no line break":         {rest + c, []string{a}, false, false, rest + c + "\n" + a + "\n", 1},
		"there":                 {rest + "  " + a + " ann \r\n" + b, []string{a + " ann"}, false, false, rest + "  " + a + " ann \r\n" + b, 0},
		"another comment":       {a + " ann\n" + b + "\n", []string{a + " bob"}, false, false, a + " bob\n" + b + "\n", 2},
		"other options":         {`from="10.0.0.0/8" ` + a + "\n", []string{`no-pty,from="10.1.0.0/16" ` + a}, false, false, `no-pty,from="10.1.0.0/16" ` + a + "\n", 2},
		"a second line":         {a + "\n" + b + "\n" + a + " again\n", []string{a}, false, false, a + "\n" + b + "\n", 1},
		"absent":                {rest + a + " x\n" + b + "\n" + a, []string{a}, true, false, rest + b + "\n", 2},
		"absent already":        {rest + b, []string{a}, true, false, rest + b, 0},
		"exclusive":             {rest + b + "\n" + a + "\n", []string{a}, false, true, "# people\n\n" + a + "\n", 2},
		"no keys":               {b, nil, false, false, b, 0},
		"commented out, not in": {"#" + a + "\n", []string{a}, false, false, "#" + a + "\n" + a + "\n", 1},
	} {
		keys, err := authorizedKeys(x.keys)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got, changes := authorize([]byte(x.old), keys, !x.absent, x.exclusive)
		if string(got) != x.want || strings.Count(changes, "\n") != x.changes {
			t.Errorf("%s:\ngot  %q\nwant %q\n%s", name, got, x.want, changes)
		}
		if again, changes := authorize(got, keys, !x.absent, x.exclusive); !bytes.Equal(again, got) || changes != "" {
			t.Errorf("%s, again: %q\n%s", name, again, changes)
		}
	}
}

func TestAuthorizedKeys(t *testing.T) {
	a := public(t, 1)
	blob := strings.Fields(a)[1]
	for name, keys := range map[string][]string{
		"nothing": {""}, "a comment": {"# " + a}, "two lines": {a + "\n" + public(t, 2)}, "another type": {"ssh-rsa " + blob}, "half": {a[:40]},
		"control": {a + " \x1b[31m"}, "twice": {a, `no-pty ` + a}, "a carriage return": {a + " x\ry"},
	} {
		if got, err := authorizedKeys(keys); err == nil {
			t.Errorf("%s: %v", name, got)
		}
	}
	_, err := authorizedKeys([]string{a, "-----BEGIN OPENSSH PRIVATE KEY-----\naHVzaA=="})
	if err == nil || strings.Contains(err.Error(), "aHVz") || !strings.Contains(err.Error(), "keys[1] is a private key") {
		t.Errorf("%v", err)
	}
	k := parseAuthorized(a + " \x1b[31mred")
	if s := k.String(); strings.Contains(s, "\x1b") || !strings.Contains(s, "SHA256:") {
		t.Errorf("%q", s)
	}
}

// FuzzAuthorize gives files that a host may have. What is not about the keys
// stays, and a second time changes nothing.
func FuzzAuthorize(f *testing.F) {
	a := public(f, 1)
	f.Add([]byte("# x\r\n"+a+" ann\n"+a), true, false)
	f.Add([]byte("\x00\n\n"+public(f, 2)), false, false)
	f.Add([]byte(`command="a \" b" `+a), true, true)
	f.Fuzz(func(t *testing.T, old []byte, present, exclusive bool) {
		keys, err := authorizedKeys([]string{a})
		if err != nil {
			t.Fatal(err)
		}
		exclusive = exclusive && present
		now, _ := authorize(old, keys, present, exclusive)
		if again, changes := authorize(now, keys, present, exclusive); !bytes.Equal(again, now) || changes != "" {
			t.Fatalf("%q, then %q\n%s", now, again, changes)
		}
		n := 0
		for line := range strings.Lines(string(now)) {
			if k := parseAuthorized(line); k != nil && k.blob == keys[0].blob {
				n++
			} else if !bytes.Contains(old, []byte(strings.TrimSuffix(line, "\n"))) {
				t.Fatalf("%q was not there", line)
			}
		}
		if n != map[bool]int{true: 1}[present] {
			t.Fatalf("the key is there %d times: %q", n, now)
		}
	})
}

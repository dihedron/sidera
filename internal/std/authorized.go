package std

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"strings"

	"github.com/dihedron/sidera/pkg/sdk"
	"golang.org/x/crypto/ssh"
)

type authorizedIn struct {
	User      string   `sidera:"user,required" doc:"whose keys they are; it must exist"`
	Keys      []string `sidera:"keys,required" doc:"public keys, each a line of the file: options if wanted, type, key and comment"`
	State     string   `sidera:"state,enum=present|absent,default=present" doc:"present lets the keys in; absent takes them out"`
	Exclusive bool     `sidera:"exclusive" doc:"take every other key out"`
	Path      sdk.Path `sidera:"path" doc:"the file, where sshd looks elsewhere than in ~/.ssh/authorized_keys; its directory must exist"`
}

type authorizedOut struct {
	Path string `sidera:"path,known_after_apply" doc:"the file"`
}

// authorizedKey is a line of authorized_keys that lets a key in.
type authorizedKey struct {
	line    string
	blob    string // the key itself, by which two lines are compared
	key     ssh.PublicKey
	comment string
	options []string
}

// parseAuthorized reads one line; nil if it holds no key that Go knows. sshd
// may know more kinds, so nil says nothing about what the line lets in.
func parseAuthorized(line string) *authorizedKey {
	line = strings.Trim(line, " \t\r")
	if line == "" || line[0] == '#' {
		return nil
	}
	key, comment, options, _, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil {
		return nil
	}
	return &authorizedKey{line: line, blob: string(key.Marshal()), key: key, comment: comment, options: options}
}

// String names the key in a diff: people compare fingerprints.
func (k *authorizedKey) String() string {
	s := k.key.Type() + " " + ssh.FingerprintSHA256(k.key)
	if k.comment != "" {
		s += " " + k.comment
	}
	if len(k.options) > 0 {
		s += " (" + strings.Join(k.options, ",") + ")"
	}
	return strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return '?'
		}
		return r
	}, s)
}

// authorizedKeys checks the keys that a course gives. An error does not repeat
// the text, as somebody may have given a private key by mistake.
func authorizedKeys(lines []string) ([]*authorizedKey, error) {
	var keys []*authorizedKey
	for i, line := range lines {
		if strings.Contains(line, "PRIVATE KEY") {
			return nil, invalid("keys[%d] is a private key: give the public one, from the file that ends in .pub", i)
		}
		line = strings.Trim(line, " \t\r\n")
		k := parseAuthorized(line)
		if k == nil || strings.ContainsFunc(line, func(r rune) bool { return r < ' ' && r != '\t' || r == 0x7f }) ||
			// sshd wants the type in clear to be that of the key
			!strings.Contains(line, k.key.Type()+" "+base64.StdEncoding.EncodeToString(k.key.Marshal())) {
			return nil, invalid("keys[%d] is no public key as authorized_keys has it, such as \"ssh-ed25519 AAAA... name\"", i)
		}
		for _, other := range keys {
			if other.blob == k.blob {
				return nil, invalid("keys[%d] is there twice: %s", i, k)
			}
		}
		keys = append(keys, k)
	}
	return keys, nil
}

// authorize gives the file as it must be, and what that changes. Lines that
// are not about the keys stay as they are, byte for byte. sshd reads on after a
// line whose options do not fit, so a second line of a key goes.
func authorize(old []byte, keys []*authorizedKey, present, exclusive bool) (now []byte, changes string) {
	want := map[string]*authorizedKey{}
	for _, k := range keys {
		want[k.blob] = k
	}
	done := map[string]bool{}
	var out bytes.Buffer
	var b strings.Builder
	for raw := range bytes.Lines(old) {
		text := strings.Trim(string(raw), " \t\r\n")
		have := parseAuthorized(text)
		var k *authorizedKey
		if have != nil {
			k = want[have.blob]
		}
		switch {
		case k != nil && present && !done[k.blob]:
			done[k.blob] = true
			if have.line != k.line {
				fmt.Fprintf(&b, "  - %s\n  + %s\n", have, k)
				out.WriteString(k.line + "\n")
				continue
			}
		case k != nil:
			fmt.Fprintf(&b, "  - %s\n", have)
			continue
		case exclusive && have != nil:
			fmt.Fprintf(&b, "  - %s\n", have)
			continue
		case exclusive && text != "" && text[0] != '#':
			b.WriteString("  - a line that is no key known to sidera\n")
			continue
		}
		out.Write(raw)
	}
	if present {
		for _, k := range keys {
			if done[k.blob] {
				continue
			}
			if n := out.Len(); n > 0 && out.Bytes()[n-1] != '\n' {
				out.WriteByte('\n')
			}
			fmt.Fprintf(&b, "  + %s\n", k)
			out.WriteString(k.line + "\n")
		}
	}
	return out.Bytes(), b.String()
}

// userAuthorizedKeys plans user.authorized_keys. In the home of a user all is
// done with the rights of that user, as they could otherwise lead root
// elsewhere with a link. A file elsewhere is one like others: file.content
// writes it, with its checks.
func userAuthorizedKeys(ctx sdk.Ctx, h sdk.Host, in authorizedIn) (p sdk.Plan[authorizedOut], _ func(*authorizedOut) error, err error) {
	if err := account("user", in.User); err != nil {
		return p, nil, err
	}
	keys, err := authorizedKeys(in.Keys)
	if err != nil {
		return p, nil, err
	}
	present := in.State == "present"
	switch {
	case in.Exclusive && !present:
		return p, nil, invalid("exclusive goes with state = \"present\"")
	case in.Exclusive && len(keys) == 0:
		return p, nil, invalid("exclusive without a key would let nobody in: file.absent removes the file")
	}
	if in.Path != "" {
		return authorizedElsewhere(ctx, h, in, keys, present)
	}
	o, err := do(ctx, h, sdk.Script{Name: "authorized_keys", Args: []string{"look", in.User}})
	if err != nil {
		return p, nil, err
	}
	if o.Truncated {
		return p, nil, sdk.Errorf("too_large", "the authorized_keys of %s is too large", in.User)
	}
	file, old, there := in.User, []byte(nil), false
	if home := o.Get("home"); home != "" {
		p.Out.Path = home + "/.ssh/authorized_keys"
		file = p.Out.Path
		head, rest, ok := bytes.Cut(o.Stdout, []byte("\n"))
		words := strings.Fields(string(head))
		if !ok || len(words) == 0 {
			return p, nil, fmt.Errorf("%s: cannot read it as %s: %q", file, in.User, head)
		}
		old, there = rest, words[len(words)-1] == "there"
		if there || present && len(keys) > 0 {
			for _, w := range words[:len(words)-1] {
				p.Diff += fmt.Sprintf("%s: %s\n", file, map[string]string{"directory": "its directory gets the mode 0700", "file": "mode 0600"}[w])
			}
		}
	}
	now, changes := authorize(old, keys, present, in.Exclusive)
	if changes != "" {
		p.Diff += file + ":\n" + changes
	}
	p.Changed = p.Diff != ""
	return p, func(out *authorizedOut) error {
		o, err := do(ctx, h, sdk.Script{Name: "authorized_keys", Args: []string{"set", in.User, checksum(old), checksum(now)}, Stdin: now})
		if err == nil {
			out.Path = o.Get("home") + "/.ssh/authorized_keys"
		}
		return err
	}, nil
}

// authorizedElsewhere is userAuthorizedKeys for a file that sshd finds through
// AuthorizedKeysFile, in a directory of root, so that users cannot change
// their keys. sshd reads it as the user: a new one has the mode 0644.
func authorizedElsewhere(ctx sdk.Ctx, h sdk.Host, in authorizedIn, keys []*authorizedKey, present bool) (p sdk.Plan[authorizedOut], _ func(*authorizedOut) error, err error) {
	p.Out.Path = string(in.Path)
	s, err := look(ctx, h, in.Path, true)
	if err == nil {
		err = s.regular(in.Path)
	}
	if err != nil {
		return p, nil, err
	}
	old, err := content(ctx, h, in.Path, s)
	if err != nil {
		return p, nil, err
	}
	now, changes := authorize(old, keys, present, in.Exclusive)
	if changes == "" {
		return p, nil, nil
	}
	p.Changed, p.Diff = true, fmt.Sprintf("%s, for %s:\n%s", in.Path, in.User, changes)
	_, apply, err := write(ctx, h, in.Path, s, old, now, attributes{}, "", false, nil)
	return p, func(*authorizedOut) error { return apply(nil) }, err
}

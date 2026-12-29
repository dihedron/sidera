package signin

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	ber "github.com/go-asn1-ber/asn1-ber"
	"github.com/go-ldap/ldap/v3"
)

const people, teams = "ou=people,dc=example,dc=org", "ou=groups,dc=example,dc=org"

// entry is what the directory of the tests holds.
type entry struct {
	password string
	attrs    map[string]string
}

// fakeLDAP is a directory over TLS that knows as much LDAP as the provider
// uses: bind, search, StartTLS, and filters of (|...) and (name=value).
type fakeLDAP struct {
	mu      sync.Mutex
	entries map[string]*entry
	binds   []string
	tls     *tls.Config
}

func newFake(t *testing.T) (f *fakeLDAP, ca []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "ldap"}, NotAfter: time.Now().Add(time.Hour), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, c, c, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	f = &fakeLDAP{entries: map[string]*entry{
		"cn=sidera,dc=example,dc=org": {password: "service"},
		"uid=alice," + people:         {"alice-pw", map[string]string{"uid": "alice", "entryUUID": "u-1"}},
		"uid=bob," + people:           {"bob-pw", map[string]string{"uid": "bob"}},
		"cn=twin1," + people:          {"twin-pw", map[string]string{"uid": "twin", "entryUUID": "u-2"}},
		"cn=twin2," + people:          {"twin-pw", map[string]string{"uid": "twin", "entryUUID": "u-3"}},
		"cn=ops," + teams:             {"", map[string]string{"cn": "ops", "member": "uid=alice," + people}},
		"cn=all," + teams:             {"", map[string]string{"cn": "all", "member": "cn=ops," + teams}},
		"cn=loop," + teams:            {"", map[string]string{"cn": "loop", "member": "cn=all," + teams}},
	}, tls: &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12}}
	return f, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// listen serves until the test ends, and gives the address.
func (f *fakeLDAP) listen(t *testing.T, overTLS bool) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			if overTLS {
				c = tls.Server(c, f.tls)
			}
			go f.serve(c)
		}
	}()
	return l.Addr().String()
}

func (f *fakeLDAP) serve(c net.Conn) {
	defer func() { _ = c.Close() }()
	for {
		p, err := ber.ReadPacket(c)
		if err != nil || len(p.Children) < 2 {
			return
		}
		id, op := p.Children[0].Value.(int64), p.Children[1]
		send := func(tag ber.Tag, code uint16, entries ...*ber.Packet) {
			m := ber.Encode(ber.ClassUniversal, ber.TypeConstructed, ber.TagSequence, nil, "")
			m.AppendChild(ber.NewInteger(ber.ClassUniversal, ber.TypePrimitive, ber.TagInteger, id, ""))
			r := ber.Encode(ber.ClassApplication, ber.TypeConstructed, tag, nil, "")
			if entries == nil {
				r.AppendChild(ber.NewInteger(ber.ClassUniversal, ber.TypePrimitive, ber.TagEnumerated, uint64(code), ""))
				entries = []*ber.Packet{octets(""), octets("")}
			}
			for _, e := range entries {
				r.AppendChild(e)
			}
			m.AppendChild(r)
			_, _ = c.Write(m.Bytes())
		}
		switch op.Tag {
		case ldap.ApplicationBindRequest:
			dn, pw := op.Children[1].Value.(string), op.Children[2].Data.String()
			f.mu.Lock()
			f.binds = append(f.binds, dn)
			e := f.entries[dn]
			f.mu.Unlock()
			code := uint16(ldap.LDAPResultInvalidCredentials)
			if pw == "" || e != nil && pw == e.password { // an empty one is anonymous, and good
				code = 0
			}
			send(ldap.ApplicationBindResponse, code)
		case ldap.ApplicationSearchRequest:
			base := op.Children[0].Value.(string)
			filter, _ := ldap.DecompileFilter(op.Children[6])
			limit := op.Children[3].Value.(int64)
			code := uint16(0)
			for dn, e := range f.all() {
				if !strings.HasSuffix(dn, base) || !matches(filter, e.attrs) {
					continue
				}
				if limit--; limit < 0 {
					code = ldap.LDAPResultSizeLimitExceeded
					break
				}
				attrs := ber.Encode(ber.ClassUniversal, ber.TypeConstructed, ber.TagSequence, nil, "")
				for k, v := range e.attrs {
					a := ber.Encode(ber.ClassUniversal, ber.TypeConstructed, ber.TagSequence, nil, "")
					a.AppendChild(octets(k))
					set := ber.Encode(ber.ClassUniversal, ber.TypeConstructed, ber.TagSet, nil, "")
					set.AppendChild(octets(v))
					a.AppendChild(set)
					attrs.AppendChild(a)
				}
				send(ldap.ApplicationSearchResultEntry, 0, octets(dn), attrs)
			}
			send(ldap.ApplicationSearchResultDone, code)
		case ldap.ApplicationExtendedRequest: // StartTLS
			send(ldap.ApplicationExtendedResponse, 0)
			c = tls.Server(c, f.tls)
		default:
			return
		}
	}
}

func octets(s string) *ber.Packet {
	return ber.NewString(ber.ClassUniversal, ber.TypePrimitive, ber.TagOctetString, s, "")
}

func (f *fakeLDAP) all() map[string]*entry {
	f.mu.Lock()
	defer f.mu.Unlock()
	all := map[string]*entry{}
	for k, v := range f.entries {
		all[k] = v
	}
	return all
}

func (f *fakeLDAP) set(dn string, e *entry) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.entries[dn] = e
	if e == nil {
		delete(f.entries, dn)
	}
}

func matches(filter string, attrs map[string]string) bool {
	for _, part := range strings.Split(strings.TrimPrefix(filter, "(|"), ")") {
		k, v, ok := strings.Cut(strings.TrimPrefix(part, "("), "=")
		if ok && attrs[k] == v {
			return true
		}
	}
	return false
}

func settingsFor(address string, ca []byte) LDAP {
	return LDAP{
		Name: "corp", Title: "Corp", Allow: []string{"ops"}, URL: "ldaps://" + address, CA: ca, BindDN: "cn=sidera,dc=example,dc=org", Password: "service",
		Users: people, UserFilter: "(uid={username})", ID: "entryUUID", Groups: teams,
	}
}

func provider(t *testing.T, c LDAP) Password {
	t.Helper()
	p, err := NewLDAP(c)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLDAP(t *testing.T) {
	f, ca := newFake(t)
	c := settingsFor(f.listen(t, true), ca)
	p := provider(t, c)
	if p.Name() != "corp" || p.Title() != "Corp" || !reflect.DeepEqual(p.Allow(), []string{"ops"}) {
		t.Errorf("%+v", p)
	}
	id, state, err := p.SignIn(t.Context(), "alice", "alice-pw")
	if err != nil || id.Provider != "corp" || id.Subject != "u-1" || id.Name != "alice" || !reflect.DeepEqual(id.Groups, []string{"ops"}) {
		t.Fatalf("%+v, %v", id, err)
	}
	for _, x := range [][2]string{{"alice", "wrong"}, {"alice", ""}, {"nobody", "x"}, {"twin", "twin-pw"}, {"*", "alice-pw"}, {"alice)(uid=*", "alice-pw"}, {"", "x"}} {
		before := len(f.binds)
		if _, _, err := p.SignIn(t.Context(), x[0], x[1]); !errors.Is(err, ErrDenied) {
			t.Errorf("%q: %v", x, err)
		}
		// a name that nobody has costs as many questions as a wrong password
		if n := len(f.binds) - before; CheckName(x[0]) && x[1] != "" && n != 2 {
			t.Errorf("%q: %d binds", x, n)
		}
	}
	if _, _, err := p.SignIn(t.Context(), "bob", "bob-pw"); err == nil || errors.Is(err, ErrDenied) {
		t.Errorf("an entry without an identifier: %v", err)
	}

	id, _, err = p.Again(t.Context(), state)
	if err != nil || id.Subject != "u-1" || len(id.Groups) != 1 {
		t.Errorf("again: %+v, %v", id, err)
	}
	f.set("cn=ops,"+teams, nil)
	if id, _, err = p.Again(t.Context(), state); err != nil || len(id.Groups) != 0 {
		t.Errorf("without the group: %+v, %v", id, err)
	}
	f.set("uid=alice,"+people, nil)
	if _, _, err = p.Again(t.Context(), state); !errors.Is(err, ErrDenied) {
		t.Errorf("gone: %v", err)
	}
	if _, _, err = p.Again(t.Context(), []byte("nonsense")); !errors.Is(err, ErrDenied) {
		t.Errorf("no state: %v", err)
	}
}

func TestLDAPNested(t *testing.T) {
	f, ca := newFake(t)
	f.set("cn=ops,"+teams, &entry{"", map[string]string{"cn": "ops", "member": "uid=alice," + people, "uniqueMember": "cn=loop," + teams}})
	c := settingsFor(f.listen(t, true), ca)
	c.Nested = true
	id, _, err := provider(t, c).SignIn(t.Context(), "alice", "alice-pw")
	if err != nil || !reflect.DeepEqual(id.Groups, []string{"all", "loop", "ops"}) {
		t.Errorf("%+v, %v", id, err)
	}
	for i := range maxGroups + 1 {
		f.set(fmt.Sprintf("cn=g%d,%s", i, teams), &entry{"", map[string]string{"cn": "g", "member": "uid=alice," + people}})
	}
	if _, _, err := provider(t, c).SignIn(t.Context(), "alice", "alice-pw"); err == nil || errors.Is(err, ErrDenied) {
		t.Errorf("too many groups are no refusal and no short list: %v", err)
	}
}

// A directory that does not answer, or is another one, is no refusal: people
// at work are not thrown out for it.
func TestLDAPBroken(t *testing.T) {
	f, ca := newFake(t)
	_, other := newFake(t)
	good := settingsFor(f.listen(t, true), ca)
	start := good
	start.URL, start.StartTLS = "ldap://"+f.listen(t, false), true
	if _, _, err := provider(t, start).SignIn(t.Context(), "alice", "alice-pw"); err != nil {
		t.Errorf("StartTLS: %v", err)
	}
	for what, change := range map[string]func(*LDAP){
		"closed":        func(c *LDAP) { c.URL = "ldaps://127.0.0.1:1" },
		"another CA":    func(c *LDAP) { c.CA = other },
		"service":       func(c *LDAP) { c.Password = "wrong" },
		"StartTLS's CA": func(c *LDAP) { c.URL, c.StartTLS, c.CA = start.URL, true, other },
	} {
		c := good
		change(&c)
		p := provider(t, c)
		if _, _, err := p.SignIn(t.Context(), "alice", "alice-pw"); err == nil || errors.Is(err, ErrDenied) {
			t.Errorf("%s: %v", what, err)
		}
		if _, _, err := p.Again(t.Context(), []byte(`"alice"`)); err == nil || errors.Is(err, ErrDenied) {
			t.Errorf("%s, again: %v", what, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := provider(t, good).SignIn(ctx, "alice", "alice-pw"); err == nil || errors.Is(err, ErrDenied) {
		t.Errorf("cancelled: %v", err)
	}
}

func TestNewLDAP(t *testing.T) {
	for want, change := range map[string]func(*LDAP){
		"want ldaps://HOST":     func(c *LDAP) { c.URL = "ldaps://" },
		"passwords go over it":  func(c *LDAP) { c.URL = "ldap://x" },
		"has TLS from":          func(c *LDAP) { c.StartTLS = true },
		"want bind_dn":          func(c *LDAP) { c.Password = "" },
		"want users and":        func(c *LDAP) { c.Groups = "" },
		"want {username}":       func(c *LDAP) { c.UserFilter = "(uid=x)" },
		"user_filter \"(uid={u": func(c *LDAP) { c.UserFilter = "(uid={username}" },
		"want id":               func(c *LDAP) { c.ID = "" },
		"no certificate":        func(c *LDAP) { c.CA = []byte("x") },
		"users \"x\"":           func(c *LDAP) { c.Users = "x" },
	} {
		c := settingsFor("x", nil)
		change(&c)
		if _, err := NewLDAP(c); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
}

func TestText(t *testing.T) {
	for _, x := range []struct{ attribute, in, want string }{
		{"entryUUID", "29d739a8", "29d739a8"}, {"entryUUID", "\xff\x00", "ff00"}, {"objectguid", "abcd", "61626364"},
	} {
		if got := text(x.attribute, []byte(x.in)); got != x.want {
			t.Errorf("%q: %s", x, got)
		}
	}
}

// Whatever somebody types, it stays one value of the filter.
func FuzzFilter(f *testing.F) {
	for _, s := range []string{"alice", "*", "a)(uid=*", `\2a`, "{username}", "é", "a\x00b"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, name string) {
		p, err := ldap.CompileFilter(filter("(uid={username})", name))
		if err != nil {
			t.Fatalf("%q: %v", name, err)
		}
		if name != "" && (p.Tag != ldap.FilterEqualityMatch || p.Children[1].Data.String() != name && utf8.ValidString(name)) {
			t.Errorf("%q: %v", name, p)
		}
		if CheckName(name) && strings.ContainsAny(name, "*()\\\x00\n") {
			t.Errorf("%q is taken for a name", name)
		}
	})
}

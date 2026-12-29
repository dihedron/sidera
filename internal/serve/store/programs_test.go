package store

import (
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"testing"

	"github.com/dihedron/sidera/internal/redact"
)

// program is a program with a token.
func program(t *testing.T, s *Store, account string, admin Actor, name string) (id int64, token string) {
	t.Helper()
	id, err := s.AddProgram(t.Context(), account, admin, name)
	if err != nil {
		t.Fatal(err)
	}
	token, err = s.AddToken(t.Context(), account, admin, id, "build-server", 90, nil)
	if err != nil {
		t.Fatal(err)
	}
	return id, token
}

// denied counts the entries of the audit log about refused tokens.
func denied(t *testing.T, s *Store, account string, admin Actor) (out []Entry) {
	t.Helper()
	all, err := s.Audit(t.Context(), account, admin, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range all {
		if e.Action == "call with a token" {
			out = append(out, e)
		}
	}
	return out
}

func TestTokens(t *testing.T) {
	s, account, admin := fresh(t)
	ctx := t.Context()
	id, token := program(t, s, account, admin, "ci-shop")
	if redact.New().String("it is "+token+".") != "it is "+redact.Mask+"." {
		t.Errorf("the redactor does not know a token by its form")
	}
	c, err := s.Call(ctx, account, token, "192.0.2.1")
	if err != nil || c.Name != "ci-shop/build-server" || c.ID != id || c.Program.String() != "ci-shop (program)" {
		t.Fatalf("%+v, %v", c, err)
	}
	u, tokens, err := s.ProgramOf(ctx, account, admin, id)
	if err != nil || u.Name != "ci-shop" || len(tokens) != 1 || tokens[0].UsedAt == nil || tokens[0].Ended() || tokens[0].EndsSoon() {
		t.Fatalf("%+v, %+v, %v", u, tokens, err)
	}
	var kept string
	if err := s.pool.QueryRow(ctx, `SELECT string_agg(t::text, '') FROM tokens t`).Scan(&kept); err != nil || strings.Contains(kept, token) {
		t.Errorf("the database has the token: %v", err)
	}
	_, err = s.Call(ctx, "another", token, "192.0.2.1")
	want(t, "in another account", err, ErrToken)

	// one that has ended, or is about to
	for _, days := range []int{-1, 13} { // in this order: it counts afterwards
		ended := days < 0
		if _, err := s.pool.Exec(ctx, `UPDATE tokens SET ends_at = now() + $2 * interval '1 day' WHERE account = $1`, account, days); err != nil {
			t.Fatal(err)
		}
		_, tokens, err := s.ProgramOf(ctx, account, admin, id)
		if err != nil || tokens[0].Ended() != ended || tokens[0].EndsSoon() == ended {
			t.Errorf("%d days: %+v, %v", days, tokens, err)
		}
		var target error
		if ended {
			target = ErrToken
		}
		_, err = s.Call(ctx, account, token, "192.0.2.2")
		want(t, "a token that ends", err, target)
	}

	// of a program that is disabled, enabled again, and then taken away
	want(t, "disable", s.SetDisabled(ctx, account, admin, id, true), nil)
	_, err = s.Call(ctx, account, token, "192.0.2.3")
	want(t, "disabled", err, ErrToken)
	want(t, "enable", s.SetDisabled(ctx, account, admin, id, false), nil)
	_, err = s.Call(ctx, account, token, "192.0.2.3")
	want(t, "enabled", err, nil)
	want(t, "of another program", s.RemoveToken(ctx, account, admin, id+1, tokens[0].ID), ErrNotFound)
	want(t, "take away", s.RemoveToken(ctx, account, admin, id, tokens[0].ID), nil)
	want(t, "take away twice", s.RemoveToken(ctx, account, admin, id, tokens[0].ID), ErrNotFound)
	_, err = s.Call(ctx, account, token, "192.0.2.4")
	want(t, "taken away", err, ErrToken)

	var why []string
	for _, e := range denied(t, s, account, admin) {
		why = append(why, e.Actor+" "+e.Source+" "+e.Object)
	}
	if got, want := strings.Join(why, "; "), "? 192.0.2.4 unknown; ci-shop/build-server 192.0.2.3 the program is disabled; ci-shop/build-server 192.0.2.2 it has ended"; got != want {
		t.Errorf("the audit log says %q, want %q", got, want)
	}
}

func TestTokenLimits(t *testing.T) {
	s, account, admin := fresh(t)
	ctx := t.Context()
	id, _ := program(t, s, account, admin, "ci-shop")
	dora := add(t, s, account, admin, "dora")
	for what, days := range map[string]int{"none": 0, "too many": 366} {
		if _, err := s.AddToken(ctx, account, admin, id, "x", days, nil); err == nil {
			t.Errorf("days: %s", what)
		}
	}
	_, err := s.AddToken(ctx, account, admin, id, "a/b", 90, nil)
	if err == nil {
		t.Error("a name with a slash")
	}
	_, err = s.AddToken(ctx, account, admin, id, "build-server", 90, nil)
	want(t, "the same name", err, ErrExists)
	_, err = s.AddToken(ctx, account, admin, dora.ID, "x", 90, nil)
	want(t, "for a person", err, ErrNotFound)
	_, err = s.AddToken(ctx, account, dora, id, "x", 90, nil)
	want(t, "by somebody without a role", err, ErrDenied)
	_, err = s.AddProgram(ctx, account, dora, "mine")
	want(t, "a program of theirs", err, ErrDenied)
	_, _, err = s.ProgramOf(ctx, account, dora, id)
	want(t, "looking at it", err, ErrDenied)
	_, _, err = s.ProgramOf(ctx, account, admin, dora.ID)
	want(t, "a person as a program", err, ErrNotFound)

	// many at once do not get past the limit
	var wg sync.WaitGroup
	for _, name := range strings.Split("abcdefgh", "") {
		wg.Go(func() { _, _ = s.AddToken(ctx, account, admin, id, name, 90, nil) })
	}
	wg.Wait()
	if _, tokens, err := s.ProgramOf(ctx, account, admin, id); err != nil || len(tokens) != MaxTokens {
		t.Errorf("%d tokens, %v", len(tokens), err)
	}
}

// A program does what its roles say, but never what takes a person, also when
// a group would allow it.
func TestProgramIsNoPerson(t *testing.T) {
	s, account, admin := fresh(t)
	ctx := t.Context()
	id, token := program(t, s, account, admin, "ci-shop")
	c, err := s.Call(ctx, account, token, "192.0.2.1")
	if err != nil {
		t.Fatal(err)
	}
	want(t, "without a role", s.Allowed(ctx, account, c.Actor, See, Account), ErrDenied)
	for _, role := range []Role{Administrator, Approver} {
		if err := s.Grant(ctx, account, admin, Subject{User: id}, role, Account); err == nil || !strings.Contains(err.Error(), "takes a person") {
			t.Errorf("%s: %v", role, err)
		}
	}
	want(t, "operator", s.Grant(ctx, account, admin, Subject{User: id}, Operator, Account), nil)
	want(t, "operate", s.Allowed(ctx, account, c.Actor, Operate, Account), nil)

	group, err := s.AddGroup(ctx, account, admin, Local, "admins")
	want(t, "group", err, nil)
	want(t, "grant", s.Grant(ctx, account, admin, Subject{Group: group}, Administrator, Account), nil)
	want(t, "member", s.SetMember(ctx, account, admin, group, id, true), nil)
	want(t, "administer", s.Allowed(ctx, account, c.Actor, Administer, Account), ErrDenied)
	want(t, "approve", s.Allowed(ctx, account, c.Actor, Approve, Account), ErrDenied)
	want(t, "edit a fleet", s.Allowed(ctx, account, c.Actor, EditFleet, Account), nil)
	// and it is not the administrator that must be left
	want(t, "the last person", s.Revoke(ctx, account, admin, Subject{User: admin.ID}, Administrator, Account), ErrLastAdministrator)

	_, err = s.SignIn(ctx, account, "ci-shop", token, "test")
	want(t, "sign in", err, ErrSignIn)
	want(t, "a password", s.ResetPassword(ctx, account, admin, id, password), ErrNotFound)
	if _, err := s.Enter(ctx, account, Identity{Provider: Program, Subject: "ci-shop", Groups: []string{"g"}}, []string{"g"}, "test"); err == nil {
		t.Error("a provider can be called program")
	}
}

func TestNetworks(t *testing.T) {
	for text, want := range map[string]string{
		"": "[]", " \n": "[]", "192.0.2.7/24, 198.51.100.7\n2001:db8::1/32": "[192.0.2.0/24 198.51.100.7/32 2001:db8::/32]",
	} {
		if got, err := ParseNetworks(text); err != nil || fmt.Sprint(got) != want {
			t.Errorf("%q: %v, %v", text, got, err)
		}
	}
	for _, text := range []string{"web1", "192.0.2.0/33", "::ffff:192.0.2.0/120", "fe80::1%eth0", strings.Repeat("192.0.2.1 ", 21)} {
		if got, err := ParseNetworks(text); err == nil {
			t.Errorf("%q: %v", text, got)
		}
	}

	s, account, admin := fresh(t)
	ctx := t.Context()
	id, _ := program(t, s, account, admin, "ci-shop")
	token, err := s.AddToken(ctx, account, admin, id, "office", 90, []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("2001:db8::/32")})
	if err != nil {
		t.Fatal(err)
	}
	for source, target := range map[string]error{
		"192.0.2.9": nil, "::ffff:192.0.2.9": nil, "2001:db8::5": nil, "198.51.100.1": ErrToken, "": ErrToken, "2001:db9::1": ErrToken, "2001:db9::2": ErrToken,
	} {
		_, err := s.Call(ctx, account, token, source)
		want(t, "from "+source, err, target)
	}
	// the last two are one network, which is written once
	if got := denied(t, s, account, admin); len(got) != 3 || got[0].Object != "not from this address" {
		t.Errorf("%+v", got)
	}
}

// Whatever is typed, a network that is taken is one that can match.
func FuzzNetworks(f *testing.F) {
	for _, x := range []string{"192.0.2.0/24, ::1", "10.0.0.0/8\n2001:db8::/32", "1.2.3.4/", "%", "::ffff:1.2.3.4"} {
		f.Add(x)
	}
	f.Fuzz(func(t *testing.T, text string) {
		got, err := ParseNetworks(text)
		if err != nil {
			return
		}
		for _, p := range got {
			if !p.IsValid() || p != p.Masked() || !within([]netip.Prefix{p}, p.Addr().String()) {
				t.Errorf("%q: %v", text, p)
			}
		}
	})
}

// What a client says to be the place of an event is one, or an error.
func FuzzPlace(f *testing.F) {
	for _, x := range []string{"1.42", "0.0", "1", "-1.2", "999999999.999999999999999999", "1.2\n"} {
		f.Add(x)
	}
	f.Fuzz(func(t *testing.T, text string) {
		p, err := ParsePlace(text)
		if again, e := ParsePlace(p.String()); err == nil && (e != nil || again != p || p.Part < 0 || p.Seq < 0) {
			t.Errorf("%q: %+v, %+v", text, p, again)
		}
	})
}

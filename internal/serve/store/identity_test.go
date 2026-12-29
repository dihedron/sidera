package store

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

var allow = []string{"staff"}

func identity(groups ...string) Identity {
	return Identity{Provider: "corp", Subject: "u-1", Name: "Alice", Groups: groups}
}

// groupsOf are the groups of a user, as the pages show them.
func groupsOf(t *testing.T, s *Store, account string, admin Actor, user int64) []string {
	t.Helper()
	groups, err := s.Groups(t.Context(), account, admin)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, g := range groups {
		if slices.ContainsFunc(g.Members, func(m Member) bool { return m.ID == user }) {
			out = append(out, g.String())
		}
	}
	return out
}

func TestEnter(t *testing.T) {
	s, account, admin := fresh(t)
	ctx := t.Context()
	want(t, "groups", s.KnowGroups(ctx, account, "corp", allow), nil)
	want(t, "the same groups", s.KnowGroups(ctx, account, "corp", allow), nil)
	_, err := s.Enter(ctx, account, identity("others"), allow, "x")
	want(t, "in no group that may", err, ErrNotAllowed)
	_, err = s.Enter(ctx, account, identity(), nil, "x")
	want(t, "nobody may", err, ErrNotAllowed)

	u, err := s.Enter(ctx, account, identity("staff", "thousands", "ops"), allow, "x")
	if err != nil || u.String() != "Alice (corp)" || u.MustChange || u.LastSeen == nil {
		t.Fatalf("%+v, %v", u, err)
	}
	alice := Actor{ID: u.ID, Name: u.String()}
	want(t, "no role yet", s.Allowed(ctx, account, alice, See, Account), ErrDenied)
	if got := groupsOf(t, s, account, admin, u.ID); !slices.Equal(got, []string{"staff (corp)"}) {
		t.Errorf("%q", got)
	}

	// a group that an administrator adds counts from the next sign-in on; the
	// local one of the same name is another
	ops, err := s.AddGroup(ctx, account, admin, "corp", "ops")
	want(t, "add group", err, nil)
	local, err := s.AddGroup(ctx, account, admin, Local, "ops")
	want(t, "add local group", err, nil)
	want(t, "grant", s.Grant(ctx, account, admin, Subject{Group: ops}, Viewer, Account), nil)
	want(t, "grant", s.Grant(ctx, account, admin, Subject{Group: local}, Operator, Account), nil)
	renamed := identity("staff", "ops")
	renamed.Name = "Alice B.\n\x1b[31m" + strings.Repeat("x", 200)
	again, err := s.Enter(ctx, account, renamed, allow, "x")
	if err != nil || again.ID != u.ID || !strings.HasPrefix(again.Name, "Alice B.[31mxx") || len(again.Name) != 100 {
		t.Errorf("%+v, %v", again, err)
	}
	want(t, "through the group", s.Allowed(ctx, account, alice, See, Account), nil)
	want(t, "not through the local one", s.Allowed(ctx, account, alice, Operate, Account), ErrDenied)
	want(t, "into a provider's group by hand", s.SetMember(ctx, account, admin, ops, admin.ID, true), ErrNotFound)
	want(t, "out of one by hand", s.SetMember(ctx, account, admin, ops, u.ID, false), ErrNotFound)
	want(t, "into a local one", s.SetMember(ctx, account, admin, local, u.ID, true), nil)
	if _, err := s.Enter(ctx, account, identity("staff"), allow, "x"); err != nil {
		t.Fatal(err)
	}
	if got := groupsOf(t, s, account, admin, u.ID); !slices.Equal(got, []string{"ops", "staff (corp)"}) {
		t.Errorf("after the provider took ops away: %q", got)
	}

	// the same subject elsewhere is somebody else
	other := identity("staff")
	other.Provider = "partner"
	if o, err := s.Enter(ctx, account, other, allow, "x"); err != nil || o.ID == u.ID {
		t.Errorf("%+v, %v", o, err)
	}
	want(t, "disable", s.SetDisabled(ctx, account, admin, u.ID, true), nil)
	_, err = s.Enter(ctx, account, identity("staff"), allow, "x")
	want(t, "disabled", err, ErrNotAllowed)
	for _, bad := range []Identity{{Provider: Local, Subject: "admin"}, {Provider: "corp"}, {Subject: "x"}, {Provider: "corp", Subject: "a\x00"}, {Provider: "corp", Subject: "\xff"}, {Provider: "corp", Subject: strings.Repeat("x", 256)}} {
		bad.Groups = allow
		if u, err := s.Enter(ctx, account, bad, allow, "x"); err == nil {
			t.Errorf("%+v is %+v", bad, u)
		}
	}
	for _, bad := range []string{"", " x", "a\nb", strings.Repeat("x", 101)} {
		if _, err := s.AddGroup(ctx, account, admin, "corp", bad); err == nil {
			t.Errorf("group %q", bad)
		}
	}
}

func TestAskAgain(t *testing.T) {
	s, account, admin := fresh(t)
	ctx := t.Context()
	want(t, "groups", s.KnowGroups(ctx, account, "corp", allow), nil)
	u, err := s.Enter(ctx, account, identity("staff"), allow, "x")
	want(t, "enter", err, nil)
	token, err := s.NewSession(ctx, account, u.ID, []byte("refresh"), "")
	want(t, "session", err, nil)
	var sealed []byte
	if err := s.pool.QueryRow(ctx, `SELECT state FROM sessions WHERE account = $1`, account).Scan(&sealed); err != nil || bytes.Contains(sealed, []byte("refresh")) {
		t.Errorf("the database holds %q, %v", sealed, err)
	}
	if _, err := unseal("another token", sealed); err == nil {
		t.Error("the state opens with another token")
	}
	ago := func(column, time string) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, `UPDATE sessions SET `+column+` = now() - $2::text::interval WHERE account = $1`, account, time); err != nil {
			t.Fatal(err)
		}
	}
	if _, now, err := s.ToAsk(ctx, account, token); now || err != nil {
		t.Errorf("at once: %v, %v", now, err)
	}
	ago("asked_at", "6 minutes")
	var told atomic.Int64
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if state, now, err := s.ToAsk(ctx, account, token); err != nil || now && string(state) != "refresh" {
				t.Errorf("%q, %v", state, err)
			} else if now {
				told.Add(1)
			}
		})
	}
	wg.Wait()
	if told.Load() != 1 {
		t.Errorf("%d of 8 requests ask", told.Load())
	}

	// no answer for a while ends nothing; for long, the session
	ago("answered_at", "34 minutes")
	_, err = s.Session(ctx, account, token)
	want(t, "no answer for a while", err, nil)
	want(t, "an answer", s.Answered(ctx, account, token, u, identity("staff"), []byte("second"), allow), nil)
	ago("asked_at", "6 minutes")
	if state, _, err := s.ToAsk(ctx, account, token); string(state) != "second" || err != nil {
		t.Errorf("%q, %v", state, err)
	}
	ago("answered_at", "36 minutes")
	_, err = s.Session(ctx, account, token)
	want(t, "no answer for long", err, ErrNotFound)

	other := identity("staff")
	other.Subject = "u-2"
	for what, id := range map[string]Identity{"out of the group": identity(), "somebody else": other} {
		if _, err := s.Enter(ctx, account, identity("staff"), allow, "x"); err != nil {
			t.Fatal(err)
		}
		token, err := s.NewSession(ctx, account, u.ID, []byte("x"), "")
		want(t, "session", err, nil)
		want(t, what, s.Answered(ctx, account, token, u, id, []byte("x"), allow), ErrNotAllowed)
		_, err = s.Session(ctx, account, token)
		want(t, what, err, ErrNotFound)
		if got := groupsOf(t, s, account, admin, u.ID); got != nil {
			t.Errorf("%s: still in %q", what, got)
		}
	}
}

func TestEndedAtTheProvider(t *testing.T) {
	s, account, _ := fresh(t)
	ctx := t.Context()
	u, err := s.Enter(ctx, account, identity("staff"), allow, "x")
	want(t, "enter", err, nil)
	session := func(sid string) string {
		t.Helper()
		token, err := s.NewSession(ctx, account, u.ID, []byte("x"), sid)
		want(t, "session", err, nil)
		return token
	}
	one, two := session("s-1"), session("s-2")
	for _, x := range []struct {
		provider, subject, sid string
		ended                  int64
	}{{"other", "u-1", "s-1", 0}, {"corp", "u-2", "s-1", 0}, {"corp", "u-1", "s-1", 1}} {
		if n, err := s.Ended(ctx, account, x.provider, x.subject, x.sid); n != x.ended || err != nil {
			t.Errorf("%+v: %d, %v", x, n, err)
		}
	}
	_, err = s.Session(ctx, account, one)
	want(t, "the one that ended", err, ErrNotFound)
	_, err = s.Session(ctx, account, two)
	want(t, "the other one", err, nil)
	if n, err := s.Ended(ctx, account, "corp", "u-1", ""); n != 1 || err != nil {
		t.Errorf("all of a subject: %d, %v", n, err)
	}
	if _, err := s.Ended(ctx, account, "corp", "", ""); err == nil {
		t.Error("everybody's")
	}
}

func TestEmergency(t *testing.T) {
	s, account, admin := fresh(t)
	ctx := t.Context()
	add(t, s, account, admin, "breakglass")
	add(t, s, account, admin, "bob")
	s.o.Emergency = "breakglass"
	_, err := s.SignIn(ctx, account, "bob", password, "x")
	want(t, "another local user", err, ErrSignIn)
	_, err = s.SignIn(ctx, account, "breakglass", password, "x")
	want(t, "the emergency user", err, nil)
	log, err := s.Audit(ctx, account, admin, 0, 100)
	if err != nil || !strings.Contains(fmt.Sprint(log), "breakglass x emergency sign in  ok") {
		t.Errorf("%v, %v", log, err)
	}
}

// Guesses at a provider's user count apart from those at a local one.
func TestAttempts(t *testing.T) {
	s, account, admin := fresh(t)
	ctx := t.Context()
	add(t, s, account, admin, "alice")
	var wait *WaitError
	for i := range freeUser + 1 {
		if err := s.Attempt(ctx, account, "corp", "alice", fmt.Sprint(i)); err != nil && !errors.As(err, &wait) {
			t.Fatal(err)
		}
	}
	if wait == nil {
		t.Error("no delay")
	}
	_, err := s.SignIn(ctx, account, "alice", password, "x")
	want(t, "the local one", err, nil)
	want(t, "refused", s.Refused(ctx, account, "corp", "alice", "x"), nil)
}

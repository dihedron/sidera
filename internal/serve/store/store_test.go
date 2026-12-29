package store

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dihedron/sidera/internal/durability/dbos/dbostest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	dbostest.Remove()
	os.Exit(code)
}

const password = "correct horse battery"

var accounts atomic.Int64

// fresh is the shared database with an account of its own, and its
// administrator.
func fresh(t *testing.T) (s *Store, account string, admin Actor) {
	t.Helper()
	s, err := Open(t.Context(), dbostest.Shared(t).URL(), "", Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	account = fmt.Sprintf("a%d", accounts.Add(1))
	first, err := s.FirstUser(t.Context(), account, "admin")
	if err != nil || first == "" {
		t.Fatalf("first user: %q, %v", first, err)
	}
	u, err := s.SignIn(t.Context(), account, "admin", first, "test")
	if err != nil || !u.MustChange {
		t.Fatalf("%+v, %v", u, err)
	}
	return s, account, Actor{ID: u.ID, Name: u.Name, Source: "test"}
}

func add(t *testing.T, s *Store, account string, admin Actor, name string) Actor {
	t.Helper()
	id, err := s.AddUser(t.Context(), account, admin, name, password)
	if err != nil {
		t.Fatal(err)
	}
	return Actor{ID: id, Name: name, Source: "test"}
}

func want(t *testing.T, what string, err, target error) {
	t.Helper()
	if !errors.Is(err, target) || (target == nil) != (err == nil) {
		t.Errorf("%s: got %v, want %v", what, err, target)
	}
}

func TestMigrate(t *testing.T) {
	// servers that start at once make the tables once
	url := dbostest.Shared(t).URL()
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			s, err := Open(t.Context(), url, "", Options{})
			if err != nil {
				t.Error(err)
				return
			}
			s.Close()
		})
	}
	wg.Wait()
	s, _, _ := fresh(t)
	if _, err := s.pool.Exec(t.Context(), `INSERT INTO migrations VALUES (999)`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = s.pool.Exec(context.Background(), `DELETE FROM migrations WHERE version = 999`) }()
	if _, err := Open(t.Context(), url, "", Options{}); err == nil || !strings.Contains(err.Error(), "newer sidera") {
		t.Errorf("tables of a newer sidera: %v", err)
	}
}

// The web role finds the tables of a worker, works with the rights that it
// gives, and refuses tables of another version.
func TestWebUser(t *testing.T) {
	pg := dbostest.Shared(t)
	s, account, admin := fresh(t)
	ctx := t.Context()
	if _, err := Open(ctx, pg.URL(), "", Options{WebUser: "nobody_there"}); err == nil || !strings.Contains(err.Error(), "nobody_there") {
		t.Errorf("a user that does not exist: %v", err)
	}
	pg.SQL(t, `CREATE ROLE "web ""user" LOGIN`)
	owner, err := Open(ctx, pg.URL(), "", Options{WebUser: `web "user`})
	if err != nil {
		t.Fatal(err)
	}
	owner.Close()
	u, err := url.Parse(pg.URL())
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.User(`web "user`)
	web, err := Open(ctx, u.String(), "", Options{NoMigrate: true})
	if err != nil {
		t.Fatal(err)
	}
	defer web.Close()
	if err := web.Ping(ctx); err != nil {
		t.Error(err)
	}
	add(t, web, account, admin, "dora")
	for _, sql := range []string{"DELETE FROM audit", "UPDATE audit SET result = 'ok'", "INSERT INTO migrations VALUES (999)", "DROP TABLE users"} {
		if _, err := web.pool.Exec(ctx, sql); err == nil {
			t.Errorf("the web role may %s", sql)
		}
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO migrations VALUES (999)`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = s.pool.Exec(context.Background(), `DELETE FROM migrations WHERE version = 999`) }()
	if _, err := Open(ctx, u.String(), "", Options{NoMigrate: true}); err == nil || !strings.Contains(err.Error(), "version 999") {
		t.Errorf("tables of another version: %v", err)
	}
}

func TestFirstUser(t *testing.T) {
	s, account, _ := fresh(t)
	if p, err := s.FirstUser(t.Context(), account, "admin"); p != "" || err != nil {
		t.Errorf("a second first user: %q, %v", p, err)
	}
}

func TestSignIn(t *testing.T) {
	s, account, admin := fresh(t)
	ctx := t.Context()
	bob := add(t, s, account, admin, "bob")
	u, err := s.SignIn(ctx, account, "BOB", password, "1.1.1.1")
	if err != nil || u.ID != bob.ID {
		t.Fatalf("%+v, %v", u, err)
	}
	for _, c := range [][2]string{{"bob", "wrong"}, {"nobody", password}, {"it is a password", password}, {"bob", strings.Repeat("x", maxPassword+1)}} {
		_, err := s.SignIn(ctx, account, c[0], c[1], "1.1.1.1")
		want(t, c[0], err, ErrSignIn)
	}
	_, err = s.SignIn(ctx, "another", "bob", password, "1.1.1.1")
	want(t, "another account", err, ErrSignIn)
	if err := s.SetDisabled(ctx, account, admin, bob.ID, true); err != nil {
		t.Fatal(err)
	}
	_, err = s.SignIn(ctx, account, "bob", password, "1.1.1.1")
	want(t, "disabled", err, ErrSignIn)
	// a name that is no name may be a password: the log does not have it
	log, err := s.Audit(ctx, account, admin, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if text := fmt.Sprint(log); strings.Contains(text, "it is a password") || !strings.Contains(text, "bob 1.1.1.1 sign in  denied") {
		t.Errorf("%s", text)
	}
}

// Guesses are counted before the password is looked at: many at once get no
// more tries than one after another.
func TestGuessing(t *testing.T) {
	s, account, admin := fresh(t)
	bob := add(t, s, account, admin, "bob")
	var tried, refused atomic.Int64
	var wg sync.WaitGroup
	start := time.Now()
	for i := range 20 {
		wg.Go(func() {
			_, err := s.SignIn(t.Context(), account, "bob", "wrong", fmt.Sprint("addr", i))
			var wait *WaitError
			switch {
			case errors.Is(err, ErrSignIn):
				tried.Add(1)
			case errors.As(err, &wait) && wait.For >= time.Second && wait.For <= maxUser:
				refused.Add(1)
			default:
				t.Error(err)
			}
		})
	}
	wg.Wait()
	// on a slow machine some waits pass meanwhile: 1 s, 2 s, 4 s and so on
	most := int64(freeUser)
	for passed, wait := time.Second, 2*time.Second; passed <= time.Since(start); passed, wait = passed+wait, 2*wait {
		most++
	}
	if n := tried.Load(); n < freeUser || n > most || n+refused.Load() != 20 {
		t.Errorf("%d tried, %d refused", n, refused.Load())
	}
	if _, err := s.pool.Exec(t.Context(), `UPDATE attempts SET last_at = now(), failures = 50 WHERE account = $1 AND who = $2`, account, key("user", "bob")); err != nil {
		t.Fatal(err)
	}
	var wait *WaitError
	if _, err := s.SignIn(t.Context(), account, "bob", password, "elsewhere"); !errors.As(err, &wait) {
		t.Errorf("the right password, too soon: %v", err)
	}
	if _, err := s.pool.Exec(t.Context(), `UPDATE attempts SET last_at = last_at - interval '1 minute' WHERE account = $1`, account); err != nil {
		t.Fatal(err)
	}
	if u, err := s.SignIn(t.Context(), account, "bob", password, "elsewhere"); err != nil || u.ID != bob.ID {
		t.Errorf("after the wait: %v", err)
	}
}

// One good password does not wipe out the failures of its address.
func TestGuessingWithAnAccount(t *testing.T) {
	s, account, admin := fresh(t)
	add(t, s, account, admin, "mallory")
	var wait *WaitError
	for i := range freeSource + 3 {
		if i%4 == 3 {
			if _, err := s.SignIn(t.Context(), account, "mallory", password, "evil"); err != nil {
				t.Fatalf("try %d: %v", i, err)
			}
		}
		if _, err := s.SignIn(t.Context(), account, fmt.Sprint("user", i), "guess", "evil"); errors.As(err, &wait) {
			return
		}
	}
	t.Error("no delay for the address")
}

func TestSessions(t *testing.T) {
	s, account, admin := fresh(t)
	ctx := t.Context()
	bob := add(t, s, account, admin, "bob")
	session := func() string {
		t.Helper()
		token, err := s.NewSession(ctx, account, bob.ID, nil, "")
		if err != nil {
			t.Fatal(err)
		}
		if u, err := s.Session(ctx, account, token); err != nil || u.Name != "bob" {
			t.Fatalf("%+v, %v", u, err)
		}
		return token
	}
	ended := func(what, token string) {
		t.Helper()
		_, err := s.Session(ctx, account, token)
		want(t, what, err, ErrNotFound)
	}
	set := func(column, ago, token string) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, `UPDATE sessions SET `+column+` = now() - $3::text::interval WHERE account = $1 AND token_hash = $2`, account, key("session", token), ago); err != nil {
			t.Fatal(err)
		}
	}
	token := session()
	_, err := s.Session(ctx, "another", token)
	want(t, "another account", err, ErrNotFound)
	set("seen_at", "31 minutes", token)
	ended("unused", token)
	token = session()
	set("created_at", "481 minutes", token)
	ended("too old", token)
	token = session()
	want(t, "sign out", s.EndSession(ctx, account, token), nil)
	ended("signed out", token)
	token = session()
	want(t, "change password", s.ChangePassword(ctx, account, "bob", password, "another long one", "x"), nil)
	ended("password changed", token)
	token = session()
	want(t, "disable", s.SetDisabled(ctx, account, admin, bob.ID, true), nil)
	ended("disabled", token)
}

func TestPasswords(t *testing.T) {
	s, account, admin := fresh(t)
	ctx := t.Context()
	bob := add(t, s, account, admin, "bob")
	for _, bad := range []string{"short", strings.Repeat("x", maxPassword+1)} {
		if _, err := s.AddUser(ctx, account, admin, "carol", bad); err == nil {
			t.Errorf("password of %d bytes", len(bad))
		}
	}
	if err := checkNewPassword("a.very.long.name", "A.very.long.name"); err == nil {
		t.Error("the name as a password")
	}
	want(t, "wrong old", s.ChangePassword(ctx, account, "bob", "wrong", "another long one", "x"), ErrSignIn)
	if err := s.ChangePassword(ctx, account, "bob", password, password, "x"); err == nil {
		t.Error("the same password again")
	}
	want(t, "change", s.ChangePassword(ctx, account, "bob", password, "another long one", "x"), nil)
	if u, err := s.SignIn(ctx, account, "bob", "another long one", "x"); err != nil || u.MustChange {
		t.Errorf("%+v, %v", u, err)
	}
	want(t, "reset by himself", s.ResetPassword(ctx, account, bob, bob.ID, "yet another one"), ErrDenied)
	want(t, "reset", s.ResetPassword(ctx, account, admin, bob.ID, "yet another one"), nil)
	if u, err := s.SignIn(ctx, account, "bob", "yet another one", "x"); err != nil || !u.MustChange {
		t.Errorf("%+v, %v", u, err)
	}
	want(t, "reset nobody", s.ResetPassword(ctx, account, admin, 1<<40, "yet another one"), ErrNotFound)
	for _, h := range []string{"", "$argon2id$v=19$m=1,t=0,p=1$AAAA$AAAA", "$argon2id$v=19$m=65536,t=3,p=4$!$AAAA", "$argon2i$v=19$m=1,t=1,p=1$AAAA$AAAA", "$argon2id$v=19$m=99999999,t=1,p=1$AAAA$AAAA"} {
		if ok, err := checkPassword(ctx, "x", h); ok || err == nil {
			t.Errorf("hash %q: %v, %v", h, ok, err)
		}
	}
}

// The same name at another provider is somebody else, who has no password here.
func TestSameNameElsewhere(t *testing.T) {
	s, account, admin := fresh(t)
	ctx := t.Context()
	var id int64
	if err := s.pool.QueryRow(ctx, `INSERT INTO users (account, provider, subject, name) VALUES ($1, 'sso', 'f81d4fae', 'admin') RETURNING id`, account).Scan(&id); err != nil {
		t.Fatal(err)
	}
	want(t, "the other admin", s.Allowed(ctx, account, Actor{ID: id, Name: "admin"}, See, Account), ErrDenied)
	want(t, "a password for it", s.ResetPassword(ctx, account, admin, id, password), ErrNotFound)
	if _, err := s.pool.Exec(ctx, `INSERT INTO users (account, provider, subject, name) VALUES ($1, 'sso', 'carol', 'carol')`, account); err != nil {
		t.Fatal(err)
	}
	_, err := s.SignIn(ctx, account, "carol", password, "x")
	want(t, "sign in with a password", err, ErrSignIn)
	add(t, s, account, admin, "carol")
}

// Every role, action and object of the table in the spec.
func TestAllow(t *testing.T) {
	const roles = 5
	voyage := Object{Kind: OfVoyage, ID: 7, Project: 1, Fleet: 2}
	objects := []Object{Account, {Kind: OfProject, ID: 1}, {Kind: OfFleet, ID: 2}, voyage}
	can := map[Role]string{Viewer: "see", Operator: "see operate", FleetManager: "see edit fleet", Approver: "see approve", Administrator: "see operate edit fleet approve administer"}
	if len(can) != roles || len(allows) != roles {
		t.Fatal("a role without a test")
	}
	for role, actions := range can {
		for _, a := range []Action{See, Operate, EditFleet, Approve, Administer} {
			has := strings.Contains(actions, string(a))
			for _, o := range objects {
				if got := Allow([]Grant{{role, o.Kind, o.ID}}, a, o); got != has {
					t.Errorf("%s on %s: %s is %v", role, o, a, got)
				}
				if got := Allow([]Grant{{role, OfAccount, 0}}, a, o); got != has {
					t.Errorf("%s on the account: %s %s is %v", role, a, o, got)
				}
				if o.Kind != OfAccount && Allow([]Grant{{role, o.Kind, o.ID + 1}, {role, OfVoyage, 1}, {role, OfVoyage, 2}}, a, o) {
					t.Errorf("%s on another object: %s %s", role, a, o)
				}
			}
			project, fleet := Grant{role, OfProject, 1}, Grant{role, OfFleet, 2}
			// to approve takes the project only: nobody is an approver of a fleet
			if Allow([]Grant{project}, a, voyage) != (has && a == Approve) || Allow([]Grant{fleet}, a, voyage) {
				t.Errorf("%s on half of a voyage: %s", role, a)
			}
			if got := Allow([]Grant{project, fleet}, a, voyage); got != (has && a != Administer) {
				t.Errorf("%s on project and fleet: %s the voyage is %v", role, a, got)
			}
		}
	}
	if Allow(nil, See, Account) || Allow([]Grant{{Administrator, OfVoyage, 0}}, See, Object{Kind: OfVoyage}) || Allow([]Grant{{"root", OfAccount, 0}}, See, Account) {
		t.Error("allowed without a grant")
	}
	// viewer of the one and operator of the other cannot apply
	if Allow([]Grant{{Viewer, OfProject, 1}, {Operator, OfFleet, 2}}, Operate, voyage) {
		t.Error("a viewer of the project applies its voyage")
	}
}

func TestGrants(t *testing.T) {
	s, account, admin := fresh(t)
	ctx := t.Context()
	bob, carol := add(t, s, account, admin, "bob"), add(t, s, account, admin, "carol")
	project := Object{Kind: OfProject, ID: 5}
	want(t, "before", s.Allowed(ctx, account, bob, See, project), ErrDenied)
	want(t, "nobody", s.Allowed(ctx, account, Actor{}, See, project), ErrDenied)
	ops, err := s.AddGroup(ctx, account, admin, Local, "ops")
	if err != nil {
		t.Fatal(err)
	}
	want(t, "to a group", s.Grant(ctx, account, admin, Subject{Group: ops}, Operator, project), nil)
	want(t, "twice", s.Grant(ctx, account, admin, Subject{Group: ops}, Operator, project), ErrExists)
	want(t, "join", s.SetMember(ctx, account, admin, ops, bob.ID, true), nil)
	want(t, "a member", s.Allowed(ctx, account, bob, Operate, project), nil)
	want(t, "of another account", s.Allowed(ctx, "another", bob, See, project), ErrDenied)
	want(t, "leave", s.SetMember(ctx, account, admin, ops, bob.ID, false), nil)
	want(t, "no member", s.Allowed(ctx, account, bob, Operate, project), ErrDenied)

	want(t, "bob grants", s.Grant(ctx, account, bob, Subject{User: bob.ID}, Administrator, Account), ErrDenied)
	want(t, "administrator of a project", s.Grant(ctx, account, admin, Subject{User: bob.ID}, Administrator, project), nil)
	want(t, "grants on it", s.Grant(ctx, account, bob, Subject{User: carol.ID}, Viewer, project), nil)
	want(t, "not elsewhere", s.Grant(ctx, account, bob, Subject{User: carol.ID}, Viewer, Object{Kind: OfProject, ID: 6}), ErrDenied)
	want(t, "not on users", s.SetDisabled(ctx, account, bob, carol.ID, true), ErrDenied)
	if u, err := s.Users(ctx, account, bob); !errors.Is(err, ErrDenied) || u != nil {
		t.Errorf("%v, %v", u, err)
	}
	want(t, "revoke", s.Revoke(ctx, account, admin, Subject{User: bob.ID}, Administrator, project), nil)
	want(t, "revoke again", s.Revoke(ctx, account, admin, Subject{User: bob.ID}, Administrator, project), ErrNotFound)
	want(t, "revoked", s.Grant(ctx, account, bob, Subject{User: carol.ID}, Operator, project), ErrDenied)
	for _, bad := range []error{
		s.Grant(ctx, account, admin, Subject{User: bob.ID}, FleetManager, project),
		s.Grant(ctx, account, admin, Subject{}, Viewer, project),
		s.Grant(ctx, account, admin, Subject{User: bob.ID, Group: ops}, Viewer, project),
	} {
		if bad == nil {
			t.Error("a grant that means nothing")
		}
	}
	want(t, "to nobody", s.Grant(ctx, account, admin, Subject{User: 1 << 40}, Viewer, project), ErrNotFound)
}

// An account keeps somebody who can administer it, also when two
// administrators remove each other at once.
func TestLastAdministrator(t *testing.T) {
	s, account, admin := fresh(t)
	ctx := t.Context()
	want(t, "revoke", s.Revoke(ctx, account, admin, Subject{User: admin.ID}, Administrator, Account), ErrLastAdministrator)
	want(t, "disable", s.SetDisabled(ctx, account, admin, admin.ID, true), ErrLastAdministrator)
	want(t, "still", s.Allowed(ctx, account, admin, Administer, Account), nil)
	for i := range 5 {
		bob := add(t, s, account, admin, fmt.Sprint("bob", i))
		want(t, "grant", s.Grant(ctx, account, admin, Subject{User: bob.ID}, Administrator, Account), nil)
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for n, p := range [][2]Actor{{admin, bob}, {bob, admin}} {
			wg.Go(func() { errs[n] = s.SetDisabled(ctx, account, p[0], p[1].ID, true) })
		}
		wg.Wait()
		if (errs[0] == nil) == (errs[1] == nil) {
			t.Fatalf("both or none: %v", errs)
		}
		if errs[1] == nil {
			admin = bob
		}
	}
}

func TestAudit(t *testing.T) {
	s, account, admin := fresh(t)
	ctx := t.Context()
	bob := add(t, s, account, admin, "bob")
	_, _ = s.AddUser(ctx, account, bob, "carol", password)
	_, _ = s.AddUser(ctx, account, admin, "bob", password)
	log, err := s.Audit(ctx, account, admin, 0, 3)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range log {
		got = append(got, strings.Join([]string{e.Actor, e.Source, e.Action, e.Object, e.Result}, "/"))
	}
	if w := []string{"admin/test/add user/bob/failed", "bob/test/add user/carol/denied", "admin/test/add user/bob/ok"}; !slices.Equal(got, w) {
		t.Errorf("got  %q\nwant %q", got, w)
	}
	if more, err := s.Audit(ctx, account, admin, log[2].ID, 100); err != nil || len(more) != 2 {
		t.Errorf("older: %v, %v", more, err)
	}
	_, err = s.Audit(ctx, account, bob, 0, 1)
	want(t, "bob reads it", err, ErrDenied)
	for _, sql := range []string{`UPDATE audit SET actor = 'x'`, `DELETE FROM audit`, `TRUNCATE audit`} {
		if _, err := s.pool.Exec(ctx, sql); err == nil || !strings.Contains(err.Error(), "only added to") {
			t.Errorf("%s: %v", sql, err)
		}
	}
}

// Every query names the account, and every table has it first in its key and
// in each foreign key, so that no row refers to another account.
func TestEveryQueryNamesTheAccount(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	statement := regexp.MustCompile(`(?i)^\s*(SELECT|INSERT|UPDATE|DELETE|WITH)\b`)
	n := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			for _, arg := range call.Args {
				var text strings.Builder
				ast.Inspect(arg, func(x ast.Node) bool {
					if l, ok := x.(*ast.BasicLit); ok && l.Kind == token.STRING {
						s, _ := strconv.Unquote(l.Value)
						text.WriteString(s)
					}
					_, inner := x.(*ast.CallExpr)
					return !inner
				})
				q := text.String()
				if !statement.MatchString(q) || strings.Contains(q, "migrations") || strings.Contains(q, "advisory") || q == "SELECT now()" {
					continue
				}
				n++
				if !strings.Contains(q, "account = $1") && !regexp.MustCompile(`(?s)INSERT INTO \w+ (AS \w+ )?\(account, .*VALUES \(\$1,`).MatchString(q) {
					t.Errorf("%s does not name the account: %s", name, q)
				}
			}
			return true
		})
	}
	if n < 20 {
		t.Errorf("%d queries found", n)
	}

	s, _, _ := fresh(t)
	rows, err := s.pool.Query(t.Context(), `SELECT c.conrelid::regclass::text || ': ' || pg_get_constraintdef(c.oid) FROM pg_constraint c
		WHERE c.connamespace = 'sidera_serve'::regnamespace AND c.contype IN ('p', 'f', 'u') ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	keys := 0
	for rows.Next() {
		var def string
		if err := rows.Scan(&def); err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(def, "migrations:") {
			continue
		}
		keys++
		if !regexp.MustCompile(`: [A-Z ]*\(account\b`).MatchString(def) || strings.Contains(def, "REFERENCES") && !regexp.MustCompile(`REFERENCES \w+\(account,`).MatchString(def) {
			t.Error(def)
		}
	}
	if rows.Err() != nil || keys < 12 {
		t.Errorf("%d keys, %v", keys, rows.Err())
	}
}

// Whoever is told of the audit log hears of each entry that is kept, once.
func TestAudited(t *testing.T) {
	s, account, admin := fresh(t)
	ctx := t.Context()
	var told []Entry
	s.o.Audited = func(a string, e Entry) {
		if a != account {
			t.Errorf("account %s", a)
		}
		told = append(told, e)
	}
	bob := add(t, s, account, admin, "bob")
	_, _ = s.AddUser(ctx, account, bob, "carol", password)
	_, _ = s.AddUser(ctx, account, admin, "bob", password)
	_, _ = s.SignIn(ctx, account, "bob", "wrong", "test")
	_, _ = s.SignIn(ctx, account, "bob", password, "test")
	kept, err := s.Audit(ctx, account, admin, 0, len(told))
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(kept)
	if len(told) != 5 || !slices.EqualFunc(told, kept, func(a, b Entry) bool {
		return a.ID == b.ID && a.At.Equal(b.At) && a.Action == b.Action && a.Result == b.Result
	}) {
		t.Errorf("told %+v\nkept %+v", told, kept)
	}
}

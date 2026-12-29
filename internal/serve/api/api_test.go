package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/dihedron/sidera/internal/durability/dbos/dbostest"
	"github.com/dihedron/sidera/internal/serve/store"
)

func TestMain(m *testing.M) {
	code := m.Run()
	dbostest.Remove()
	os.Exit(code)
}

// site is the API with one program.
type site struct {
	t       *testing.T
	s       *store.Store
	h       http.Handler
	admin   store.Actor
	program int64
	token   string
	source  string
	log     *slog.Logger
}

func newSite(t *testing.T) *site {
	t.Helper()
	w := &site{t: t, source: "192.0.2.1", log: slog.New(slog.NewTextHandler(t.Output(), nil))}
	var err error
	do := func() {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	w.s, err = store.Open(t.Context(), dbostest.Shared(t).URL(), "", store.Options{})
	do()
	t.Cleanup(w.s.Close)
	w.admin = store.Server()
	_, err = w.s.FirstUser(t.Context(), t.Name(), "admin") // without whom no right is taken back
	do()
	w.program, err = w.s.AddProgram(t.Context(), t.Name(), w.admin, "ci-shop")
	do()
	w.token, err = w.s.AddToken(t.Context(), t.Name(), w.admin, w.program, "build-server", 90, nil)
	do()
	w.h = New(Options{Store: w.s, Account: t.Name(), Source: func(*http.Request) string { return w.source }, Log: w.log})
	return w
}

// call asks with some values of the header Authorization.
func (w *site) call(method, path string, authorization ...string) *http.Response {
	r := httptest.NewRequest(method, path, nil)
	r.Header["Authorization"] = authorization
	a := httptest.NewRecorder()
	w.h.ServeHTTP(a, r)
	return a.Result()
}

func TestMe(t *testing.T) {
	w := newSite(t)
	read := func() (out me) {
		t.Helper()
		a := w.call("GET", "/api/v1/me", "bearer  "+w.token) // the scheme in any case, as RFC 9110 has it
		if err := json.NewDecoder(a.Body).Decode(&out); err != nil || a.StatusCode != 200 || a.Header.Get("Content-Type") != "application/json" {
			t.Fatalf("%d, %v", a.StatusCode, err)
		}
		return out
	}
	if x := read(); x.Program != (named{w.program, "ci-shop"}) || x.Token.Name != "build-server" || x.Token.EndsAt.IsZero() || x.Roles == nil || len(x.Roles) != 0 {
		t.Errorf("%+v", x)
	}
	if err := w.s.Grant(t.Context(), t.Name(), w.admin, store.Subject{User: w.program}, store.Operator, store.Account); err != nil {
		t.Fatal(err)
	}
	if x := read(); len(x.Roles) != 1 || x.Roles[0].Role != store.Operator || x.Roles[0].On.Kind != store.OfAccount {
		t.Errorf("%+v", x)
	}
}

func TestRefused(t *testing.T) {
	w := newSite(t)
	other := strings.Repeat("A", 52)
	for _, c := range []struct {
		method, path string
		header       []string
		status       int
		code         string
	}{
		{"GET", "/api/v1/me", nil, 401, "no_token"},
		{"GET", "/api/v1/me?token=" + w.token, nil, 401, "no_token"},
		{"GET", "/api/v1/me", []string{"Basic " + w.token}, 401, "no_token"},
		{"GET", "/api/v1/me", []string{w.token}, 401, "no_token"},
		{"GET", "/api/v1/me", []string{"Bearer " + w.token, "Bearer " + w.token}, 401, "no_token"},
		{"GET", "/api/v1/me", []string{"Bearer " + w.token + "A"}, 401, "no_token"},
		{"GET", "/api/v1/me", []string{"Bearer sidera_" + other}, 401, "invalid_token"},
		{"POST", "/api/v1/me", []string{"Bearer " + w.token}, 405, "method_not_allowed"},
		{"GET", "/api/v1/users", []string{"Bearer " + w.token}, 404, "not_found"},
		{"GET", "/api/", nil, 404, "not_found"},
	} {
		a := w.call(c.method, c.path, c.header...)
		b, _ := io.ReadAll(a.Body)
		var p problem
		if err := json.Unmarshal(b, &p); err != nil || a.StatusCode != c.status || p.Status != c.status || p.Code != c.code || p.Detail == "" || a.Header.Get("Content-Type") != "application/problem+json" {
			t.Errorf("%s %s %q: %d %s", c.method, c.path, c.header, a.StatusCode, b)
		}
		described(t, document(t), c.method, c.path, a, b)
		if (c.status == 401) != (a.Header.Get("WWW-Authenticate") != "") || (c.status == 405) != (a.Header.Get("Allow") != "") {
			t.Errorf("%s %s %q: %v", c.method, c.path, c.header, a.Header)
		}
	}
	w.s.Close() // the database is gone
	if a := w.call("GET", "/api/v1/me", "Bearer "+w.token); a.StatusCode != 500 {
		t.Errorf("without a database: %d", a.StatusCode)
	}
}

// Whatever the header holds, what is taken for a token has the form of one.
func FuzzBearer(f *testing.F) {
	for _, x := range []string{"Bearer sidera_" + strings.Repeat("A7", 26), "bearer  x", "Basic eDp5", "Bearer", " Bearer sidera_", "Bearer sidera_" + strings.Repeat("A", 52) + "\n"} {
		f.Add(x)
	}
	f.Fuzz(func(t *testing.T, value string) {
		token := bearer(http.Header{"Authorization": {value}})
		if token != "" && (len(token) != 59 || !strings.HasPrefix(token, "sidera_") || !strings.HasSuffix(value, token)) {
			t.Errorf("%q: %q", value, token)
		}
	})
}

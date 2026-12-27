package web

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/dihedron/sidera/internal/durability/dbos/dbostest"
	"github.com/dihedron/sidera/internal/serve/store"
)

func TestSource(t *testing.T) {
	for _, x := range []struct {
		proxy   bool
		headers []string
		want    string
	}{
		{false, nil, "192.0.2.9"},
		{false, []string{"198.51.100.1"}, "192.0.2.9"}, // anybody can write the header
		{true, nil, "192.0.2.9"},
		{true, []string{"198.51.100.1"}, "198.51.100.1"},
		{true, []string{"203.0.113.7, 198.51.100.1"}, "198.51.100.1"}, // what the client says comes first
		{true, []string{"203.0.113.7", "198.51.100.1"}, "198.51.100.1"},
		{true, []string{"198.51.100.1, nonsense"}, "192.0.2.9"},
		{true, []string{" ::ffff:198.51.100.1 "}, "198.51.100.1"},
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = "192.0.2.9:1234"
		for _, h := range x.headers {
			r.Header.Add("X-Forwarded-For", h)
		}
		if got := (&server{Options: Options{Proxy: x.proxy}}).source(r); got != x.want {
			t.Errorf("%+v: %s", x, got)
		}
	}
}

// TestProductionPages checks what differs from the development mode: the
// cookie, HSTS, the host names, and the requests of another site.
func TestProductionPages(t *testing.T) {
	s, err := store.Open(t.Context(), dbostest.Shared(t).URL(), "", store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	h, err := New(Options{Store: s, Account: "production", Proxy: true, PublicURL: "https://sidera.example.org", Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	do := func(method, path, host, origin string) *http.Response {
		r := httptest.NewRequest(method, path, nil).WithContext(t.Context())
		r.Host = host
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Result()
	}
	r := do(http.MethodPost, "/logout", "backend:7433", "https://sidera.example.org")
	if r.StatusCode >= 400 || r.Header.Get("Strict-Transport-Security") == "" {
		t.Errorf("through a proxy that asks by another name: %d", r.StatusCode)
	}
	c := r.Cookies()
	if len(c) != 1 || c[0].Name != "__Host-sidera_session" || !c[0].Secure || !c[0].HttpOnly {
		t.Errorf("%+v", c)
	}
	if r := do(http.MethodPost, "/logout", "backend:7433", "https://evil.example.org"); r.StatusCode != http.StatusForbidden {
		t.Errorf("another site: %d", r.StatusCode)
	}
	if r := do(http.MethodGet, "/healthz", "10.0.0.1", ""); r.StatusCode != http.StatusOK {
		t.Errorf("health: %d", r.StatusCode)
	}
	s.Close()
	start := time.Now()
	if r := do(http.MethodGet, "/healthz", "10.0.0.1", ""); r.StatusCode != http.StatusServiceUnavailable || time.Since(start) > 5*time.Second {
		t.Errorf("no database: %d", r.StatusCode)
	}
	if _, err := New(Options{PublicURL: "nonsense"}); err == nil {
		t.Error("an address that is none")
	}
}

// Package api serves programs (.specs/sidera-serve-api.md): JSON over HTTP
// under /api/v1. Like the pages it only calls the store, which checks the
// rights of who asks: a program, known by the token in the request and by
// nothing else.
package api

import (
	_ "embed" // of the description
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dihedron/sidera/internal/redact"
	"github.com/dihedron/sidera/internal/serve/store"
)

//go:embed openapi.yaml
var openAPI []byte

// maxBody is the longest body of a request.
const maxBody = 1 << 20

// Options say how the API is served.
type Options struct {
	Store   *store.Store
	Account string
	// PublicURL is the address of the pages, for links to them; "" in
	// development, where it is the one that was asked.
	PublicURL string
	// Source is the address that a request comes from.
	Source func(*http.Request) string
	Log    *slog.Logger
}

type server struct {
	Options
	meter   meter
	recheck time.Duration // how often a stream looks at its token again
}

// handler answers a program. An error is sent to it.
type handler func(w http.ResponseWriter, r *http.Request, by *store.Caller) error

// routes are all requests that need a token.
func (s *server) routes() map[string]handler {
	return map[string]handler{
		"GET /api/v1/me":                          s.me,
		"GET /api/v1/voyages":                     s.voyages,
		"GET /api/v1/voyages/{id}":                s.voyage,
		"GET /api/v1/voyages/{id}/course":         s.course,
		"POST /api/v1/voyages/{id}/runs":          s.ask,
		"GET /api/v1/runs":                        s.runs,
		"GET /api/v1/runs/{id}":                   s.run,
		"POST /api/v1/runs/{id}/apply":            s.apply,
		"POST /api/v1/runs/{id}/cancel":           s.cancel,
		"GET /api/v1/runs/{id}/events":            s.events,
		"GET /api/v1/fleets":                      s.fleets,
		"GET /api/v1/fleets/{id}":                 s.fleet,
		"PUT /api/v1/fleets/{id}/hosts/{name}":    s.putHost,
		"DELETE /api/v1/fleets/{id}/hosts/{name}": s.removeHost,
		"POST /api/v1/runs/{id}/resume":           s.resume,
	}
}

// New is the handler of everything under /api/.
func New(o Options) http.Handler {
	s := &server{Options: o, recheck: recheck}
	mux := http.NewServeMux()
	for route, h := range s.routes() {
		mux.HandleFunc(route, s.in(h))
	}
	// what the API is, is no secret: it is in the source code
	mux.HandleFunc("GET /api/v1/openapi.yaml", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/yaml")
		_, _ = w.Write(openAPI)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		if _, pattern := mux.Handler(r); pattern != "" {
			mux.ServeHTTP(w, r)
			return
		}
		// the mux knows whether it is the path or the method, but says so in words
		var status statusOnly
		mux.ServeHTTP(&status, r)
		if allow := status.Header().Get("Allow"); allow != "" {
			w.Header().Set("Allow", allow)
			s.problem(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "This path takes "+allow+" only.")
			return
		}
		s.problem(w, r, http.StatusNotFound, "not_found", "There is no such path.")
	})
}

// statusOnly takes an answer for its headers and drops the rest.
type statusOnly struct{ header http.Header }

func (s *statusOnly) Header() http.Header {
	if s.header == nil {
		s.header = http.Header{}
	}
	return s.header
}
func (s *statusOnly) Write(b []byte) (int, error) { return len(b), nil }
func (s *statusOnly) WriteHeader(int)             {}

var tokenForm = regexp.MustCompile(`^` + redact.TokenPrefix + `[A-Z2-7]{52}$`)

// bearer is the token in the header of a request; "" if there is none, or
// something else.
func bearer(h http.Header) string {
	all := h.Values("Authorization")
	if len(all) != 1 {
		return ""
	}
	scheme, token, _ := strings.Cut(all[0], " ")
	if token = strings.TrimLeft(token, " "); !strings.EqualFold(scheme, "Bearer") || !tokenForm.MatchString(token) {
		return ""
	}
	return token
}

// in lets in a program whose token counts. The answer does not say what is
// wrong with another one: the audit log does.
func (s *server) in(h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := bearer(r.Header)
		if token == "" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="sidera"`)
			s.problem(w, r, http.StatusUnauthorized, "no_token", "Send a token of a program in the header Authorization: Bearer.")
			return
		}
		by, err := s.Store.Call(r.Context(), s.Account, token, s.Source(r))
		switch {
		case errors.Is(err, store.ErrToken):
			w.Header().Set("WWW-Authenticate", `Bearer realm="sidera", error="invalid_token"`)
			s.problem(w, r, http.StatusUnauthorized, "invalid_token", "The token is not valid here and now.")
			return
		case err != nil: // whatever it is, a stranger does not read it
			s.broken(w, r, err)
			return
		}
		if !s.meter.call(by.ID, time.Now()) {
			err = errTooFast
		} else {
			err = h(w, r, by)
		}
		if err != nil {
			s.fail(w, r, err)
		}
	}
}

// problem is an error as RFC 9457 has it. Its code never changes, so that a
// client can tell errors apart; its detail is for people.
type problem struct {
	Title  string `json:"title"`
	Status int    `json:"status"`
	Code   string `json:"code"`
	Detail string `json:"detail"`
}

func (s *server) problem(w http.ResponseWriter, r *http.Request, status int, code, detail string) {
	s.write(w, r, status, "application/problem+json", problem{http.StatusText(status), status, code, detail})
}

// refusal is an error of a request itself.
type refusal struct {
	status       int
	code, detail string
}

func (e *refusal) Error() string { return e.detail }

// bad is a request that is wrong whatever there is on the server.
func bad(code, format string, args ...any) error {
	return &refusal{http.StatusBadRequest, code, fmt.Sprintf(format, args...)}
}

// seen is for the errors of reading a thing: one that the program may not see
// is not there.
func seen(err error) error {
	if errors.Is(err, store.ErrDenied) {
		return store.ErrNotFound
	}
	return err
}

// known are the errors of the store that a client may want to tell apart.
var known = []struct {
	err    error
	status int
	code   string
}{
	{store.ErrNotFound, http.StatusNotFound, "not_found"},
	{store.ErrDenied, http.StatusForbidden, "not_allowed"},
	{store.ErrState, http.StatusConflict, "wrong_state"},
	{store.ErrMoved, http.StatusConflict, "commit_changed"},
	{store.ErrChanged, http.StatusConflict, "voyage_changed"},
	{store.ErrOfProject, http.StatusConflict, "fleet_of_project"},
	{store.ErrNoCommit, http.StatusConflict, "no_commit_approved"},
	{store.ErrFixed, http.StatusUnprocessableEntity, "voyage_sets_parameter"},
	{store.ErrPlainSecret, http.StatusUnprocessableEntity, "plain_secret"},
	{store.ErrKeyReused, http.StatusUnprocessableEntity, "key_reused"},
	{store.ErrTooMany, http.StatusTooManyRequests, "too_many_queued"},
}

// fail answers with an error.
func (s *server) fail(w http.ResponseWriter, r *http.Request, err error) {
	var (
		no    *refusal
		large *http.MaxBytesError
	)
	switch {
	case r.Context().Err() != nil: // nobody is there
		return
	case errors.As(err, &no):
		if no.status == http.StatusTooManyRequests || no.status == http.StatusServiceUnavailable {
			w.Header().Set("Retry-After", "1")
		}
		s.problem(w, r, no.status, no.code, no.detail)
		return
	case errors.As(err, &large):
		s.problem(w, r, http.StatusRequestEntityTooLarge, "too_large", fmt.Sprintf("The body is longer than %d bytes.", maxBody))
		return
	case store.Broken(err):
		s.broken(w, r, err)
		return
	}
	for _, k := range known {
		if errors.Is(err, k.err) {
			if k.status == http.StatusTooManyRequests {
				w.Header().Set("Retry-After", "10")
			}
			s.problem(w, r, k.status, k.code, err.Error())
			return
		}
	}
	s.problem(w, r, http.StatusUnprocessableEntity, "invalid", err.Error())
}

// broken answers when it is the server that fails, and logs why.
func (s *server) broken(w http.ResponseWriter, r *http.Request, err error) {
	s.Log.ErrorContext(r.Context(), "a request to the API failed", "method", r.Method, "path", r.URL.Path, "error", err)
	s.problem(w, r, http.StatusInternalServerError, "server_error", "The server could not do this. Its log says why.")
}

// write sends an answer as JSON.
func (s *server) write(w http.ResponseWriter, r *http.Request, status int, kind string, out any) {
	b, err := json.Marshal(out)
	if err != nil {
		s.Log.ErrorContext(r.Context(), "an answer of the API is not made", "path", r.URL.Path, "error", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", kind)
	w.WriteHeader(status)
	_, _ = w.Write(append(escaped(b), '\n'))
}

// ok sends an answer to a request that did what it should.
func (s *server) ok(w http.ResponseWriter, r *http.Request, out any) error {
	s.write(w, r, http.StatusOK, "application/json", out)
	return nil
}

// escaped is JSON without the characters that JSON leaves alone and a terminal
// acts on: a host may have printed them. They can only be in strings.
func escaped(b []byte) []byte {
	var out []byte
	at := 0
	for i := 0; i < len(b); {
		c, n := utf8.DecodeRune(b[i:])
		if c >= 0x7f && c < 0xa0 || c >= 0x202a && c <= 0x202e || c >= 0x2066 && c <= 0x2069 || c == 0x200e || c == 0x200f || c == 0x061c {
			out = fmt.Appendf(append(out, b[at:i]...), "\\u%04x", c)
			at = i + n
		}
		i += n
	}
	return append(out, b[at:]...)
}

// named is a thing with its number and its name.
type named struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type me struct {
	Program named `json:"program"`
	Token   struct {
		Name   string    `json:"name"`
		EndsAt time.Time `json:"ends_at"`
	} `json:"token"`
	Roles []role `json:"roles"`
}

// role is a role of the program or of one of its groups.
type role struct {
	Role store.Role `json:"role"`
	On   struct {
		Kind store.Kind `json:"kind"`
		ID   int64      `json:"id,omitzero"` // none: the whole account
	} `json:"on"`
}

// me tells a program who it is here, so that its setup can be checked.
func (s *server) me(w http.ResponseWriter, r *http.Request, by *store.Caller) error {
	grants, err := s.Store.Grants(r.Context(), s.Account, by.ID)
	if err != nil {
		return err
	}
	out := me{Program: named{by.Program.ID, by.Program.Name}, Roles: []role{}}
	out.Token.Name, out.Token.EndsAt = by.Token.Name, by.Token.EndsAt.UTC()
	for _, g := range grants {
		x := role{Role: g.Role}
		x.On.Kind, x.On.ID = g.Kind, g.ID
		out.Roles = append(out.Roles, x)
	}
	return s.ok(w, r, out)
}

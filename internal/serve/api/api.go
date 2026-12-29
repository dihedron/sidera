// Package api serves programs (.specs/sidera-serve-api.md): JSON over HTTP
// under /api/v1. Like the pages it only calls the store, which checks the
// rights of who asks: a program, known by the token in the request and by
// nothing else.
package api

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/dihedron/sidera/internal/redact"
	"github.com/dihedron/sidera/internal/serve/store"
)

// Options say how the API is served.
type Options struct {
	Store   *store.Store
	Account string
	// Source is the address that a request comes from.
	Source func(*http.Request) string
	Log    *slog.Logger
}

type server struct{ Options }

// handler answers a program. What it returns is sent as JSON.
type handler func(r *http.Request, by *store.Caller) (any, error)

// New is the handler of everything under /api/.
func New(o Options) http.Handler {
	s := &server{o}
	mux := http.NewServeMux()
	for route, h := range map[string]handler{
		"GET /api/v1/me": s.me,
	} {
		mux.HandleFunc(route, s.in(h))
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		if err != nil {
			s.fail(w, r, err)
			return
		}
		out, err := h(r, by)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		s.write(w, r, http.StatusOK, "application/json", out)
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

// fail answers with an error of the store.
func (s *server) fail(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case r.Context().Err() != nil: // nobody is there
	case errors.Is(err, store.ErrToken):
		w.Header().Set("WWW-Authenticate", `Bearer realm="sidera", error="invalid_token"`)
		s.problem(w, r, http.StatusUnauthorized, "invalid_token", "The token is not valid here and now.")
	default:
		s.Log.ErrorContext(r.Context(), "a request to the API failed", "method", r.Method, "path", r.URL.Path, "error", err)
		s.problem(w, r, http.StatusInternalServerError, "server_error", "The server could not do this. Its log says why.")
	}
}

func (s *server) write(w http.ResponseWriter, r *http.Request, status int, kind string, out any) {
	b, err := json.Marshal(out)
	if err != nil {
		s.Log.ErrorContext(r.Context(), "an answer of the API is not made", "path", r.URL.Path, "error", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", kind)
	w.WriteHeader(status)
	_, _ = w.Write(append(b, '\n'))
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
func (s *server) me(r *http.Request, by *store.Caller) (any, error) {
	grants, err := s.Store.Grants(r.Context(), s.Account, by.ID)
	if err != nil {
		return nil, err
	}
	out := me{Program: named{by.Program.ID, by.Program.Name}, Roles: []role{}}
	out.Token.Name, out.Token.EndsAt = by.Token.Name, by.Token.EndsAt.UTC()
	for _, g := range grants {
		x := role{Role: g.Role}
		x.On.Kind, x.On.ID = g.Kind, g.ID
		out.Roles = append(out.Roles, x)
	}
	return out, nil
}

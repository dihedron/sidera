// Package web serves the pages of "sidera serve" (.specs/sidera-serve.md
// §4.4): made here with html/template, their parts changed by htmx. It has no
// SSH key, starts no plugin and runs no course: it reads and writes the
// store, which checks the rights of who asks.
package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/dihedron/sidera/internal/serve/api"
	"github.com/dihedron/sidera/internal/serve/signin"
	"github.com/dihedron/sidera/internal/serve/store"
)

//go:embed pages static
var files embed.FS

// Options say how the pages are served.
type Options struct {
	Store   *store.Store
	Account string
	// Development is for a server on the loopback address, over HTTP.
	Development bool
	// Proxy is for a server behind one that ends TLS and adds the address of
	// who asks to X-Forwarded-For.
	Proxy bool
	// PublicURL is the address that people type; "" in development.
	PublicURL string
	// Providers are the ways to sign in besides the local users.
	Providers []signin.Provider
	// NoLocal keeps all local users out; Emergency is the one of them that may
	// sign in, or "" for all. The store has to know it too.
	NoLocal   bool
	Emergency string
	Version   string
	// Source is where the source code of this version is, for AGPL-3.0 §13.
	Source string
	// Identity: runs can have one, and a voyage shows the entry that it needs.
	Identity bool
	Log      *slog.Logger
}

type server struct {
	Options
	pages map[string]*template.Template
}

// New is the handler of all pages.
func New(o Options) (http.Handler, error) {
	s := &server{Options: o, pages: map[string]*template.Template{}}
	if len(s.ways())+len(s.Providers) == 0 {
		return nil, errors.New("nobody could sign in: there is no provider, and local users may not")
	}
	names, err := fs.Glob(files, "pages/*.html")
	if err != nil {
		return nil, err
	}
	common, err := template.New("").Funcs(functions("", "", false)).ParseFS(files, "pages/common/*.html")
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		t, err := template.Must(common.Clone()).ParseFS(files, name)
		if err != nil {
			return nil, err
		}
		s.pages[strings.TrimSuffix(strings.TrimPrefix(name, "pages/"), ".html")] = t
	}
	guard := http.NewCrossOriginProtection()
	if o.PublicURL != "" {
		// a proxy may ask for the server by another name than people do
		if err := guard.AddTrustedOrigin(o.PublicURL); err != nil {
			return nil, err
		}
	}
	return s.secure(guard.Handler(s.routes())), nil
}

// routes are the pages. All but the static files and the way in and out need
// a session, and all but the page to change it need a password of one's own.
func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	static := http.FileServerFS(files)
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("GET /static/{file}", func(w http.ResponseWriter, r *http.Request) {
		// a browser asks each time whether its copy is the one of this version:
		// pages of a new sidera with the scripts of the old one do not work
		if b, err := files.ReadFile("static/" + r.PathValue("file")); err == nil {
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("ETag", fmt.Sprintf(`"%x"`, sha256.Sum256(b)))
		}
		static.ServeHTTP(w, r)
	})
	// programs have tokens and no session: nothing below is for them
	mux.Handle("/api/", api.New(api.Options{Store: s.Store, Account: s.Account, PublicURL: s.PublicURL, Source: s.source, Log: s.Log}))
	mux.HandleFunc("GET /login", s.loginPage)
	mux.HandleFunc("POST /login", s.login)
	mux.HandleFunc("GET /login/{provider}", s.begin)
	mux.HandleFunc("GET /login/{provider}/callback", s.back)
	mux.HandleFunc("POST /login/{provider}/ended", s.ended)
	mux.HandleFunc("POST /logout", s.logout)
	mux.HandleFunc("GET /password", s.in(s.passwordPage))
	mux.HandleFunc("POST /password", s.in(s.password))
	for route, h := range map[string]handler{
		"GET /{$}":                                  s.voyages,
		"GET /voyages/new":                          s.newVoyage,
		"POST /voyages":                             s.addVoyage,
		"GET /voyages/{id}":                         s.voyage,
		"GET /voyages/{id}/form":                    s.voyageForm,
		"GET /voyages/{id}/edit":                    s.editVoyage,
		"POST /voyages/{id}":                        s.changeVoyage,
		"POST /voyages/{id}/runs":                   s.ask,
		"POST /voyages/{id}/remove":                 s.removeVoyage,
		"GET /voyages/{id}/schedules/new":           s.newSchedule,
		"POST /voyages/{id}/schedules":              s.addSchedule,
		"GET /schedules/times":                      s.times,
		"GET /schedules/{id}/edit":                  s.editSchedule,
		"POST /schedules/{id}":                      s.changeSchedule,
		"POST /schedules/{id}/{action}":             s.actOnSchedule,
		"GET /notices":                              s.notices,
		"GET /rules":                                s.rules,
		"GET /rules/new":                            s.newRule,
		"POST /rules":                               s.addRule,
		"GET /rules/{id}/edit":                      s.editRule,
		"POST /rules/{id}":                          s.changeRule,
		"POST /rules/{id}/{action}":                 s.actOnRule,
		"GET /runs":                                 s.runs,
		"GET /runs/{id}":                            s.run,
		"GET /runs/{id}/state":                      s.runState,
		"GET /runs/{id}/live":                       s.live,
		"GET /runs/{id}/commands/{event}":           s.commands,
		"GET /runs/{id}/requests/{event}":           s.requests,
		"GET /runs/{id}/responses/{event}":          s.responses,
		"POST /runs/{id}/cancel":                    s.cancel,
		"POST /runs/{id}/answer":                    s.answer,
		"POST /runs/{id}/resume":                    s.resume,
		"POST /runs/{id}/give-up":                   s.giveUp,
		"POST /runs/{id}/apply":                     s.applySimulated,
		"GET /fleets":                               s.fleets,
		"POST /fleets":                              s.addFleet,
		"GET /fleets/{id}":                          s.fleet,
		"POST /fleets/{id}/put":                     s.putInFleet,
		"POST /fleets/{id}/take":                    s.takeFromFleet,
		"POST /fleets/{id}/remove":                  s.removeFleet,
		"GET /projects":                             s.projects,
		"POST /projects":                            s.addProject,
		"POST /projects/{id}/remove":                s.removeProject,
		"GET /projects/{id}":                        s.project,
		"GET /projects/{id}/state":                  s.projectState,
		"POST /projects/{id}/approve":               s.approve,
		"POST /projects/{id}/approval":              s.approval,
		"POST /projects/{id}/look":                  s.look,
		"GET /people":                               s.people,
		"POST /users":                               s.addUser,
		"POST /users/{id}/{action}":                 s.changeUser,
		"POST /programs":                            s.addProgram,
		"GET /programs/{id}":                        s.program,
		"POST /programs/{id}/tokens":                s.addToken,
		"POST /programs/{id}/tokens/{token}/remove": s.removeToken,
		"POST /groups":                              s.addGroup,
		"POST /groups/{id}/{action}":                s.member,
		"POST /grants/{action}":                     s.grant,
		"GET /audit":                                s.audit,
		"GET /api-ui/":                              apiUI,
	} {
		mux.HandleFunc(route, s.in(s.settled(h)))
	}
	return mux
}

// apiUI is the page to read and try the API. It is for people who have signed
// in, but their session gives it nothing: the API wants the token of a program.
func apiUI(w http.ResponseWriter, r *http.Request, _ *asker) error {
	http.StripPrefix("/api-ui/", api.UI()).ServeHTTP(w, r)
	return nil
}

type nonceKey struct{}

// secure sets the headers of every answer, and limits what a request may send.
func (s *server) secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nonce := rand.Text()
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self' 'nonce-"+nonce+"'; style-src 'self'; img-src 'self'; connect-src 'self'; "+
			"form-action 'self'; frame-ancestors 'none'; base-uri 'none'; require-trusted-types-for 'script'; trusted-types htmx")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		if !s.Development {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		// a name that somebody points at this machine is not it
		if s.Development && !loopback(r.Host) {
			http.Error(w, "the development mode answers on localhost only", http.StatusMisdirectedRequest)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), nonceKey{}, nonce)))
	})
}

// loopback says whether the host of an address or of a request is this
// machine.
func loopback(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

// asker is who asks, and how.
type asker struct {
	store.Actor
	user  *store.User
	token string
}

// handler answers a person who has signed in. An error is shown to them.
type handler func(w http.ResponseWriter, r *http.Request, by *asker) error

const themeCookie = "sidera_theme"

// cookie is the name of the session's cookie. With the prefix __Host- a
// browser takes it only over TLS and from this very host; without TLS, in
// development, it would refuse it.
func (s *server) cookie() string {
	if s.Development {
		return "sidera_session"
	}
	return "__Host-sidera_session"
}

// setCookie gives the browser the token of the session; "" takes it away.
func (s *server) setCookie(w http.ResponseWriter, token string) {
	http.SetCookie(w, s.newCookie(s.cookie(), token))
}

// newCookie is a cookie that scripts do not see, for as long as the browser is
// open; an empty one is over at once. Lax: it comes along when another site,
// such as a provider, sends the browser here.
func (s *server) newCookie(name, value string) *http.Cookie {
	c := &http.Cookie{Name: name, Value: value, Path: "/", HttpOnly: true, Secure: !s.Development, SameSite: http.SameSiteLaxMode} //nolint:gosec // development has no TLS, and listens on loopback only
	if value == "" {
		c.MaxAge = -1
	}
	return c
}

// in lets in who has a session, and shows the others the way to sign in.
func (s *server) in(h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(s.cookie())
		var u *store.User
		if err == nil {
			u, err = s.Store.Session(r.Context(), s.Account, c.Value)
		}
		if err == nil {
			err = s.still(r.Context(), u, c.Value)
		}
		switch {
		case errors.Is(err, http.ErrNoCookie) || errors.Is(err, store.ErrNotFound):
			s.to(w, r, "/login")
			return
		case err != nil:
			s.fail(w, r, nil, err)
			return
		}
		by := &asker{Actor: store.Actor{ID: u.ID, Name: u.String(), Source: s.source(r)}, user: u, token: c.Value}
		if err := h(w, r, by); err != nil {
			s.fail(w, r, by, err)
		}
	}
}

// may tells whether the person may do action on o, for what a page offers.
func (s *server) may(r *http.Request, by *asker, action store.Action, o store.Object) (bool, error) {
	err := s.Store.Allowed(r.Context(), s.Account, by.Actor, action, o)
	if errors.Is(err, store.ErrDenied) {
		return false, nil
	}
	return err == nil, err
}

// settled sends who has a password of somebody else's making to change it.
func (s *server) settled(h handler) handler {
	return func(w http.ResponseWriter, r *http.Request, by *asker) error {
		if by.user.MustChange {
			s.to(w, r, "/password")
			return nil
		}
		return h(w, r, by)
	}
}

// health tells a load balancer whether this server can serve: the database
// answers. It says nothing else, as anybody may ask.
func (s *server) health(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	if err := s.Store.Ping(ctx); err != nil {
		s.Log.Error("the database does not answer", "error", err)
		http.Error(w, "no database", http.StatusServiceUnavailable)
		return
	}
	_, _ = io.WriteString(w, "ok\n")
}

// source is the address that a request comes from, without its port. Behind a
// proxy it is the last one of X-Forwarded-For, which the proxy added: those
// before it are what the client says of itself.
func (s *server) source(r *http.Request) string {
	if s.Proxy {
		all := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
		if a, err := netip.ParseAddr(strings.TrimSpace(all[len(all)-1])); err == nil {
			return a.Unmap().WithZone("").String()
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// to sends the browser to another page of this server: never to another one,
// whatever path holds.
func (s *server) to(w http.ResponseWriter, r *http.Request, path string) {
	path = "/" + strings.TrimLeft(path, `/\`)
	if r.Header.Get("HX-Request") != "" {
		w.Header().Set("HX-Redirect", path)
		return
	}
	http.Redirect(w, r, path, http.StatusSeeOther) //nolint:gosec // it begins with one slash, so it stays here
}

// fail shows an error: in the page that is there, or as a page of its own.
func (s *server) fail(w http.ResponseWriter, r *http.Request, by *asker, err error) {
	if r.Context().Err() != nil {
		return // nobody is there
	}
	status, text := http.StatusUnprocessableEntity, err.Error()
	var (
		wait  *store.WaitError
		large *http.MaxBytesError
	)
	switch {
	case errors.Is(err, store.ErrOwnRun):
		status, text = http.StatusForbidden, "The course wants the answer of another person than the one who asked for the run."
	case errors.Is(err, store.ErrDenied):
		status, text = http.StatusForbidden, "You are not allowed to do this."
	case errors.Is(err, store.ErrNotFound):
		status, text = http.StatusNotFound, "There is no such thing, or it is gone."
	case errors.Is(err, store.ErrSignIn):
		status = http.StatusForbidden
	case errors.As(err, &wait):
		status = http.StatusTooManyRequests
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.For.Seconds())+1))
	case errors.As(err, &large):
		status = http.StatusRequestEntityTooLarge
	case errors.Is(err, store.ErrState), errors.Is(err, store.ErrNotAsked), errors.Is(err, store.ErrMoved), errors.Is(err, store.ErrChanged), errors.Is(err, store.ErrInUse), errors.Is(err, store.ErrExists), errors.Is(err, store.ErrLastAdministrator):
		status = http.StatusConflict
	case store.Broken(err):
		s.Log.ErrorContext(r.Context(), "a request failed", "method", r.Method, "path", r.URL.Path, "error", err)
		status, text = http.StatusInternalServerError, "The server could not do this. Its log says why."
	}
	if r.Header.Get("HX-Request") != "" {
		w.Header().Set("HX-Retarget", "#errors")
		w.Header().Set("HX-Reswap", "innerHTML")
		s.render(w, r, status, "message", "alert", text)
		return
	}
	s.page(w, r, by, status, "message", "Not done", text)
}

// view is what the layout gets.
type view struct {
	Title, Path, User string
	Admin             bool // of the whole account
	Local             bool // the user, whose password is here
	Options           Options
	Data              any
}

// page writes a whole page, with the menu for the person who asked; by is nil
// before the sign-in.
func (s *server) page(w http.ResponseWriter, r *http.Request, by *asker, status int, name, title string, data any) {
	v := view{Title: title, Path: r.URL.Path, Options: s.Options, Data: data}
	if by != nil && !by.user.MustChange {
		v.User, v.Local = by.Name, by.user.Provider == store.Local
		v.Admin = s.Store.Allowed(r.Context(), s.Account, by.Actor, store.Administer, store.Account) == nil
	}
	s.render(w, r, status, name, "layout", v)
}

// render writes the template part of the page name.
func (s *server) render(w http.ResponseWriter, r *http.Request, status int, name, part string, data any) {
	nonce, _ := r.Context().Value(nonceKey{}).(string)
	theme := ""
	if c, err := r.Cookie(themeCookie); err == nil && (c.Value == "light" || c.Value == "dark") {
		theme = c.Value
	}
	var b bytes.Buffer
	if err := template.Must(s.pages[name].Clone()).Funcs(functions(nonce, theme, s.Development)).ExecuteTemplate(&b, part, data); err != nil {
		s.Log.ErrorContext(r.Context(), "a page is not made", "page", name, "error", err)
		http.Error(w, "The server could not make this page. Its log says why.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(b.Bytes())
}

const htmxConfig = `{"extensions": "hx-csp, sse", "mode": "same-origin", "noSwap": [204, 304, "5xx"], "includeIndicatorCSS": false, "implicitInheritance": false}`

// functions are those of the templates. Each hx- attribute counts only beside
// the nonce of its answer (hx-csp): text of a host cannot make one work.
func functions(nonce, theme string, development bool) template.FuncMap {
	return template.FuncMap{
		"development": func() bool { return development },
		"nonce":       func() string { return nonce },
		"hx": func() template.HTMLAttr {
			return template.HTMLAttr(`hx-nonce="` + template.HTMLEscapeString(nonce) + `"`) //nolint:gosec // our own text, escaped
		},
		"theme":      func() string { return theme },
		"htmxConfig": func() string { return htmxConfig },
		"visible":    visible,
		"shell":      shell,
		"when":       when,
		"badge":      badge,
		"short":      func(commit string) string { return commit[:min(12, len(commit))] },
		"members": func(kind string, fleet int64, edit bool, of []member) map[string]any {
			return map[string]any{"Kind": kind, "Fleet": fleet, "Edit": edit, "Members": of}
		},
	}
}

// when is a time as the pages show it; "" for none. It is in UTC, which app.js
// replaces with the time where the reader is: only the browser knows that.
func when(t any) template.HTML {
	switch t := t.(type) {
	case time.Time:
		u := t.UTC()
		return template.HTML(u.Format(`<time datetime="2006-01-02T15:04:05Z" data-local="date">2006-01-02 15:04:05 UTC</time>`)) //nolint:gosec // digits, and our own text
	case *time.Time:
		if t != nil {
			return when(*t)
		}
	}
	return ""
}

// badge is the CSS classes that give a state its colour.
func badge(state string) string {
	return "badge " + map[string]string{
		store.Succeeded: "badge-success", store.Running: "badge-info", store.Interrupted: "badge-warning", store.Waiting: "badge-warning",
		store.Failed: "badge-danger", store.Refused: "badge-danger", store.Aborted: "badge-danger",
	}[state]
}

// visible shows the characters that a terminal or a browser would act on, and
// those that change the direction of the text around them.
func visible(text string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case r < 0x20:
			return 0x2400 + r // the picture of it
		case r == 0x7f:
			return 0x2421
		case r >= 0x80 && r < 0xa0, r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069, r == 0x200e, r == 0x200f, r == 0x061c:
			return '\uFFFD'
		}
		return r
	}, text)
}

// id is the number in the path of a request. One that is no number names
// nothing, and is not found.
func id(r *http.Request) (int64, error) {
	n, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return 0, store.ErrNotFound
	}
	return n, nil
}

// number reads a field that a form fills from a list.
func number(r *http.Request, name string) (int64, error) {
	n, err := strconv.ParseInt(r.FormValue(name), 10, 64)
	if err != nil {
		return 0, errors.New("choose the " + name)
	}
	return n, nil
}

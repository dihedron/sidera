package web

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/dihedron/sidera/internal/serve/signin"
	"github.com/dihedron/sidera/internal/serve/store"
)

// signInTime bounds what a provider may take to answer.
const signInTime = 30 * time.Second

// signInForm is the form to sign in with. Ways are the providers to choose
// from; one alone is not shown.
type signInForm struct {
	Ways  []choice
	Way   string
	Error string
}

// ways are the providers, and the local users if they may sign in.
func (s *server) ways() []choice {
	var out []choice
	for _, p := range s.Providers {
		out = append(out, choice{p.Name(), p.Title()})
	}
	switch {
	case s.NoLocal:
	case s.Emergency != "":
		out = append(out, choice{store.Local, "Emergency user"})
	default:
		out = append(out, choice{store.Local, "User of sidera"})
	}
	return out
}

// provider is the one of a name, or nil.
func (s *server) provider(name string) signin.Provider {
	i := slices.IndexFunc(s.Providers, func(p signin.Provider) bool { return p.Name() == name })
	if i < 0 {
		return nil
	}
	return s.Providers[i]
}

// form shows the page to sign in, with what went wrong.
func (s *server) form(w http.ResponseWriter, r *http.Request, status int, way, wrong string) {
	s.page(w, r, nil, status, "login", "Sign in", signInForm{s.ways(), way, wrong})
}

func (s *server) loginPage(w http.ResponseWriter, r *http.Request) {
	s.form(w, r, http.StatusOK, "", "")
}

// login checks the name and the password and starts a session. The page does
// not say which of the two was wrong.
func (s *server) login(w http.ResponseWriter, r *http.Request) {
	way := r.FormValue("provider")
	if way == "" {
		way = s.ways()[0].Value
	}
	var (
		u     *store.User
		state []byte
		err   error
	)
	p := s.provider(way)
	switch {
	case p != nil:
		u, state, err = s.withPassword(r, p)
	case way == store.Local && !s.NoLocal:
		u, err = s.Store.SignIn(r.Context(), s.Account, r.FormValue("name"), r.FormValue("password"), s.source(r))
	default:
		err = errors.New("choose how to sign in")
	}
	var (
		wait *store.WaitError
		down *downError
	)
	switch {
	case errors.Is(err, store.ErrSignIn):
		s.form(w, r, http.StatusForbidden, way, store.ErrSignIn.Error())
	case errors.Is(err, store.ErrNotAllowed):
		s.form(w, r, http.StatusForbidden, way, store.ErrNotAllowed.Error())
	case errors.As(err, &wait):
		s.form(w, r, http.StatusTooManyRequests, way, wait.Error())
	case errors.As(err, &down):
		s.Log.ErrorContext(r.Context(), "a provider does not work", "provider", way, "error", down.err)
		s.form(w, r, http.StatusServiceUnavailable, way, down.Error())
	case err != nil:
		s.fail(w, r, nil, err)
	default:
		s.session(w, r, u.ID, state)
	}
}

// downError is for a provider that does not answer, or not as it should.
type downError struct {
	title string
	err   error // for the log
}

func (e *downError) Error() string { return e.title + " does not answer. Try again in a while." }

// withPassword signs somebody in with the password that a provider knows.
func (s *server) withPassword(r *http.Request, p signin.Provider) (*store.User, []byte, error) {
	ctx, cancel := context.WithTimeout(r.Context(), signInTime)
	defer cancel()
	name, source := strings.TrimSpace(r.FormValue("name")), s.source(r)
	if !signin.CheckName(name) {
		// it may be a password in the wrong field
		return nil, nil, errors.Join(store.ErrSignIn, s.Store.Refused(ctx, s.Account, p.Name(), "?", source))
	}
	who := strings.ToLower(name)
	if err := s.Store.Attempt(ctx, s.Account, p.Name(), who, source); err != nil {
		return nil, nil, err
	}
	id, state, err := p.SignIn(ctx, name, r.FormValue("password"))
	if errors.Is(err, signin.ErrDenied) {
		return nil, nil, errors.Join(store.ErrSignIn, s.Store.Refused(ctx, s.Account, p.Name(), name, source))
	}
	if err != nil {
		return nil, nil, &downError{p.Title(), err}
	}
	if err := s.Store.Forgive(ctx, s.Account, p.Name(), who, source); err != nil {
		return nil, nil, err
	}
	u, err := s.Store.Enter(ctx, s.Account, id, p.Allow(), source)
	return u, state, err
}

// still says whether the user of a session may go on: ErrNotFound if not. The
// provider of the user is asked again every few minutes of use. One that does
// not answer ends nothing at once: the store knows for how long.
func (s *server) still(ctx context.Context, u *store.User, token string) error {
	if u.Provider == store.Local {
		if !s.NoLocal && (s.Emergency == "" || u.Name == s.Emergency) {
			return nil
		}
		return errors.Join(store.ErrNotFound, s.Store.EndSession(ctx, s.Account, token))
	}
	p := s.provider(u.Provider)
	if p == nil { // the configuration has it no longer
		return errors.Join(store.ErrNotFound, s.Store.EndSession(ctx, s.Account, token))
	}
	// who breaks off the request must not get around the question
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), signInTime)
	defer cancel()
	state, now, err := s.Store.ToAsk(ctx, s.Account, token)
	if err != nil || !now {
		return err
	}
	id, state, err := p.Again(ctx, state)
	switch {
	case errors.Is(err, signin.ErrDenied):
		return errors.Join(store.ErrNotFound, s.Store.Left(ctx, s.Account, u))
	case err != nil:
		s.Log.WarnContext(ctx, "a provider does not say whether a user is still welcome", "provider", p.Name(), "user", u.ID, "error", err)
		return nil
	}
	if err := s.Store.Answered(ctx, s.Account, token, u, id, state, p.Allow()); err != nil {
		if errors.Is(err, store.ErrNotAllowed) {
			err = errors.Join(store.ErrNotFound, err)
		}
		return err
	}
	return nil
}

// session starts a session and shows the first page.
func (s *server) session(w http.ResponseWriter, r *http.Request, user int64, state []byte) {
	token, err := s.Store.NewSession(r.Context(), s.Account, user, state)
	if err != nil {
		s.fail(w, r, nil, err)
		return
	}
	s.setCookie(w, token)
	s.to(w, r, "/")
}

// logout ends the session in the store too, not only in the browser.
func (s *server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(s.cookie()); err == nil {
		if err := s.Store.EndSession(r.Context(), s.Account, c.Value); err != nil {
			s.fail(w, r, nil, err)
			return
		}
	}
	s.setCookie(w, "")
	s.to(w, r, "/login")
}

// passwordPage is for local users: the password of the others is not here.
func (s *server) passwordPage(w http.ResponseWriter, r *http.Request, by *asker) error {
	if by.user.Provider != store.Local {
		return store.ErrNotFound
	}
	s.page(w, r, by, http.StatusOK, "password", "Change the password", by.user)
	return nil
}

// password changes the password of the person, who gets a new session.
func (s *server) password(w http.ResponseWriter, r *http.Request, by *asker) error {
	if by.user.Provider != store.Local {
		return store.ErrNotFound
	}
	if r.FormValue("new") != r.FormValue("again") {
		return errors.New("the new password and its repetition differ")
	}
	if err := s.Store.ChangePassword(r.Context(), s.Account, by.Name, r.FormValue("old"), r.FormValue("new"), by.Source); err != nil {
		return err
	}
	s.session(w, r, by.ID, nil) // the change ended all of them
	return nil
}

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

// signInForm is the page to sign in with: links to the providers that people
// sign in at, and a form for those that take a password. Ways are the latter;
// one alone is not shown as a choice.
type signInForm struct {
	Links []choice
	Ways  []choice
	// Aside is what the form is folded away under, when it is for local users only
	// and the others go to a provider: they would type their password there into it.
	Aside string
	Way   string
	Error string
}

// ways are the providers that take a password, and the local users if they may
// sign in.
func (s *server) ways() []choice {
	var out []choice
	for _, p := range s.Providers {
		if _, ok := p.(signin.Password); ok {
			out = append(out, choice{p.Name(), p.Title()})
		}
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
	var links []choice
	for _, p := range s.Providers {
		if _, ok := p.(signin.Browser); ok {
			links = append(links, choice{p.Name(), p.Title()})
		}
	}
	ways, aside := s.ways(), ""
	if len(links) > 0 && len(ways) == 1 && ways[0].Value == store.Local {
		aside = ways[0].Text
	}
	s.page(w, r, nil, status, "login", "Sign in", signInForm{links, ways, aside, way, wrong})
}

func (s *server) loginPage(w http.ResponseWriter, r *http.Request) {
	s.form(w, r, http.StatusOK, "", "")
}

// login checks the name and the password and starts a session. The page does
// not say which of the two was wrong.
func (s *server) login(w http.ResponseWriter, r *http.Request) {
	way := r.FormValue("provider")
	if ways := s.ways(); way == "" && len(ways) > 0 {
		way = ways[0].Value
	}
	var (
		u     *store.User
		state []byte
		err   error
	)
	p, password := s.provider(way).(signin.Password)
	switch {
	case password:
		u, state, err = s.withPassword(r, p)
	case way == store.Local && !s.NoLocal:
		u, err = s.Store.SignIn(r.Context(), s.Account, r.FormValue("name"), r.FormValue("password"), s.source(r))
	default:
		err = errors.New("choose how to sign in")
	}
	s.signedIn(w, r, way, u, state, "", err)
}

// signedIn starts the session of somebody who signed in, or says what went
// wrong.
func (s *server) signedIn(w http.ResponseWriter, r *http.Request, way string, u *store.User, state []byte, sid string, err error) {
	var (
		wait *store.WaitError
		down *downError
	)
	switch {
	case errors.Is(err, store.ErrSignIn):
		s.form(w, r, http.StatusForbidden, way, store.ErrSignIn.Error())
	case errors.Is(err, signin.ErrDenied):
		s.form(w, r, http.StatusForbidden, way, "The sign-in did not succeed, or took too long. Try again.")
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
		s.session(w, r, u.ID, state, sid)
	}
}

// browser is the provider in the path of a request that people sign in at.
func (s *server) browser(r *http.Request) (signin.Browser, bool) {
	p, ok := s.provider(r.PathValue("provider")).(signin.Browser)
	return p, ok
}

// callback is where a provider sends the browser back to: each to an address of
// its own, so that one cannot answer for another.
func (s *server) callback(r *http.Request, p signin.Provider) string {
	at := s.PublicURL
	if at == "" { // development
		at = "http://" + r.Host
	}
	return at + "/login/" + p.Name() + "/callback"
}

// signInCookie keeps what a sign-in needs while the browser is at the provider;
// "" takes it away.
func (s *server) signInCookie(w http.ResponseWriter, value string) {
	c := s.newCookie(s.cookie()+"_begun", value) //nolint:gosec // G124: newCookie sets the attributes
	if value != "" {
		c.MaxAge = int(signin.SignInLife.Seconds())
	}
	http.SetCookie(w, c)
}

// begin sends the browser to a provider.
func (s *server) begin(w http.ResponseWriter, r *http.Request) {
	p, ok := s.browser(r)
	if !ok {
		s.fail(w, r, nil, store.ErrNotFound)
		return
	}
	to, cookie, err := p.Begin(r.Context(), s.callback(r, p))
	if err != nil {
		s.signedIn(w, r, p.Name(), nil, nil, "", &downError{p.Title(), err})
		return
	}
	s.signInCookie(w, cookie)
	http.Redirect(w, r, to, http.StatusSeeOther) //nolint:gosec // G710: the address is that of the provider in the configuration
}

// back is where the browser comes back to from a provider.
func (s *server) back(w http.ResponseWriter, r *http.Request) {
	p, ok := s.browser(r)
	if !ok {
		s.fail(w, r, nil, store.ErrNotFound)
		return
	}
	cookie := ""
	if c, err := r.Cookie(s.cookie() + "_begun"); err == nil {
		cookie = c.Value
	}
	s.signInCookie(w, "")
	u, state, sid, err := s.fromBrowser(r, p, cookie)
	s.signedIn(w, r, p.Name(), u, state, sid, err)
}

// fromBrowser finishes a sign-in at a provider. Nobody guesses a password here,
// so no attempts are counted; and what is refused goes to the log only, as
// anybody can ask for this address, and would fill the audit log.
func (s *server) fromBrowser(r *http.Request, p signin.Browser, cookie string) (*store.User, []byte, string, error) {
	ctx, cancel := context.WithTimeout(r.Context(), signInTime)
	defer cancel()
	id, state, sid, err := p.Finish(ctx, s.callback(r, p), cookie, r.URL.Query())
	if errors.Is(err, signin.ErrDenied) {
		s.Log.InfoContext(ctx, "a sign-in is refused", "provider", p.Name(), "error", err)
		return nil, nil, "", err
	}
	if err != nil {
		return nil, nil, "", &downError{p.Title(), err}
	}
	u, err := s.Store.Enter(ctx, s.Account, id, p.Allow(), s.source(r))
	return u, state, sid, err
}

// ended is what a provider calls when somebody signs out there. The message
// that it signed is all that counts: there is no cookie.
func (s *server) ended(w http.ResponseWriter, r *http.Request) {
	p, ok := s.browser(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	subject, sid, err := p.Ended(r.Context(), r.PostFormValue("logout_token"))
	if err != nil {
		s.Log.WarnContext(r.Context(), "a message that sessions ended is refused", "provider", p.Name(), "error", err)
		http.Error(w, "not a logout token of this provider", http.StatusBadRequest)
		return
	}
	if _, err := s.Store.Ended(r.Context(), s.Account, p.Name(), subject, sid); err != nil {
		s.Log.ErrorContext(r.Context(), "sessions that ended at the provider go on", "provider", p.Name(), "error", err)
		http.Error(w, "the sessions could not be ended", http.StatusServiceUnavailable)
	}
}

// downError is for a provider that does not answer, or not as it should.
type downError struct {
	title string
	err   error // for the log
}

func (e *downError) Error() string { return e.title + " does not answer. Try again in a while." }

// withPassword signs somebody in with the password that a provider knows.
func (s *server) withPassword(r *http.Request, p signin.Password) (*store.User, []byte, error) {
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
func (s *server) session(w http.ResponseWriter, r *http.Request, user int64, state []byte, sid string) {
	token, err := s.Store.NewSession(r.Context(), s.Account, user, state, sid)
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
	s.session(w, r, by.ID, nil, "") // the change ended all of them
	return nil
}

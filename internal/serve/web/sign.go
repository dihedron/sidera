package web

import (
	"errors"
	"net/http"

	"github.com/dihedron/sidera/internal/serve/store"
)

func (s *server) loginPage(w http.ResponseWriter, r *http.Request) {
	s.page(w, r, nil, http.StatusOK, "login", "Sign in", "")
}

// login checks the name and the password and starts a session. The page does
// not say which of the two was wrong.
func (s *server) login(w http.ResponseWriter, r *http.Request) {
	u, err := s.Store.SignIn(r.Context(), s.Account, r.FormValue("name"), r.FormValue("password"), s.source(r))
	var wait *store.WaitError
	switch {
	case errors.Is(err, store.ErrSignIn):
		s.page(w, r, nil, http.StatusForbidden, "login", "Sign in", store.ErrSignIn.Error())
		return
	case errors.As(err, &wait):
		s.page(w, r, nil, http.StatusTooManyRequests, "login", "Sign in", err.Error())
		return
	case err != nil:
		s.fail(w, r, nil, err)
		return
	}
	s.session(w, r, u.ID)
}

// session starts a session and shows the first page.
func (s *server) session(w http.ResponseWriter, r *http.Request, user int64) {
	token, err := s.Store.NewSession(r.Context(), s.Account, user)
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

func (s *server) passwordPage(w http.ResponseWriter, r *http.Request, by *asker) error {
	s.page(w, r, by, http.StatusOK, "password", "Change the password", by.user)
	return nil
}

// password changes the password of the person, who gets a new session.
func (s *server) password(w http.ResponseWriter, r *http.Request, by *asker) error {
	if r.FormValue("new") != r.FormValue("again") {
		return errors.New("the new password and its repetition differ")
	}
	if err := s.Store.ChangePassword(r.Context(), s.Account, by.Name, r.FormValue("old"), r.FormValue("new"), by.Source); err != nil {
		return err
	}
	s.session(w, r, by.ID) // the change ended all of them
	return nil
}

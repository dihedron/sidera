package web

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/dihedron/sidera/internal/serve/store"
)

// addProgram adds a program and shows its page, where its tokens are made.
func (s *server) addProgram(w http.ResponseWriter, r *http.Request, by *asker) error {
	n, err := s.Store.AddProgram(r.Context(), s.Account, by.Actor, r.FormValue("name"))
	if err == nil {
		s.to(w, r, "/programs/"+strconv.FormatInt(n, 10))
	}
	return err
}

// programView is a program with its tokens. Token is one that was just made,
// and is shown this once.
type programView struct {
	store.User
	Tokens    []store.Token
	Schedules []store.Schedule
	Token     string
	Most      int
	MostDays  int
	PublicURL string
}

// programOf is the program of the request.
func (s *server) programOf(r *http.Request, by *asker) (*programView, error) {
	n, err := id(r)
	if err != nil {
		return nil, err
	}
	v := &programView{Most: store.MaxTokens, MostDays: store.MaxTokenDays, PublicURL: s.PublicURL}
	if v.PublicURL == "" {
		v.PublicURL = "http://" + r.Host // of the development mode, which checked it
	}
	v.User, v.Tokens, err = s.Store.ProgramOf(r.Context(), s.Account, by.Actor, n)
	if err == nil {
		v.Schedules, err = s.Store.SchedulesOf(r.Context(), s.Account, by.Actor, n)
	}
	return v, err
}

// program shows a program.
func (s *server) program(w http.ResponseWriter, r *http.Request, by *asker) error {
	v, err := s.programOf(r, by)
	if err == nil {
		s.page(w, r, by, http.StatusOK, "program", "Program "+v.Name, v)
	}
	return err
}

// addToken makes a token and shows it. It is in the answer itself: nothing
// keeps it for a page that is asked for afterwards.
func (s *server) addToken(w http.ResponseWriter, r *http.Request, by *asker) error {
	n, err := id(r)
	if err != nil {
		return err
	}
	days, err := strconv.Atoi(r.FormValue("days"))
	if err != nil {
		return errors.New("say for how many days the token counts")
	}
	networks, err := store.ParseNetworks(r.FormValue("networks"))
	if err != nil {
		return err
	}
	token, err := s.Store.AddToken(r.Context(), s.Account, by.Actor, n, r.FormValue("name"), days, networks)
	if err != nil {
		return err
	}
	v, err := s.programOf(r, by)
	if err != nil {
		return err
	}
	v.Token = token
	if r.Header.Get("HX-Request") != "" {
		s.render(w, r, http.StatusOK, "program", "tokens", v)
		return nil
	}
	s.page(w, r, by, http.StatusOK, "program", "Program "+v.Name, v)
	return nil
}

// removeToken takes a token away.
func (s *server) removeToken(w http.ResponseWriter, r *http.Request, by *asker) error {
	n, err := id(r)
	if err != nil {
		return err
	}
	token, err := strconv.ParseInt(r.PathValue("token"), 10, 64)
	if err != nil {
		return store.ErrNotFound
	}
	if err := s.Store.RemoveToken(r.Context(), s.Account, by.Actor, n, token); err != nil {
		return err
	}
	s.to(w, r, "/programs/"+strconv.FormatInt(n, 10))
	return nil
}

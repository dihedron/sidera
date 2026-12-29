package web

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dihedron/sidera/internal/serve/store"
)

// newSchedule shows the form for a new schedule of a voyage. It simulates
// unless one chooses otherwise.
func (s *server) newSchedule(w http.ResponseWriter, r *http.Request, by *asker) error {
	n, err := id(r)
	if err != nil {
		return err
	}
	v, err := s.Store.VoyageOf(r.Context(), s.Account, by.Actor, n)
	if err != nil {
		return err
	}
	return s.scheduleFields(w, r, by, "New schedule of "+v.Name, store.Schedule{Voyage: n, Mode: store.Simulate, Late: 60})
}

// editSchedule shows the form with what a schedule is now.
func (s *server) editSchedule(w http.ResponseWriter, r *http.Request, by *asker) error {
	n, err := id(r)
	if err != nil {
		return err
	}
	c, err := s.Store.ScheduleOf(r.Context(), s.Account, by.Actor, n)
	if err != nil {
		return err
	}
	return s.scheduleFields(w, r, by, "Change "+c.Name+" of "+c.VoyageName, c)
}

// scheduleFields is the form for a schedule, for those who may add one.
func (s *server) scheduleFields(w http.ResponseWriter, r *http.Request, by *asker, title string, c store.Schedule) error {
	users, err := s.Store.Users(r.Context(), s.Account, by.Actor) // an administrator's to read
	if err != nil {
		return err
	}
	programs := slices.DeleteFunc(users, func(u store.User) bool { return u.Provider != store.Program })
	s.page(w, r, by, http.StatusOK, "schedule-edit", title, map[string]any{"Title": title, "Schedule": c, "Params": showParams(c.Params), "Programs": programs, "MaxLate": store.MaxLate})
	return nil
}

// scheduleFrom reads the form for a schedule.
func scheduleFrom(r *http.Request) (c store.Schedule, err error) {
	program, err := number(r, "program")
	if err != nil {
		return c, err
	}
	late, err := strconv.Atoi(r.FormValue("late"))
	if err != nil {
		return c, errors.New("say by how many minutes a time may be late")
	}
	c = store.Schedule{Name: r.FormValue("name"), Spec: strings.TrimSpace(r.FormValue("spec")), Zone: strings.TrimSpace(r.FormValue("zone")), Mode: r.FormValue("mode"), Program: program, Late: late}
	c.Params, err = readParams(r.FormValue("params"))
	return c, err
}

// addSchedule adds a schedule to a voyage, and shows the voyage.
func (s *server) addSchedule(w http.ResponseWriter, r *http.Request, by *asker) error {
	n, err := id(r)
	if err != nil {
		return err
	}
	c, err := scheduleFrom(r)
	if err != nil {
		return err
	}
	c.Voyage = n
	if _, err := s.Store.AddSchedule(r.Context(), s.Account, by.Actor, c); err != nil {
		return err
	}
	s.to(w, r, "/voyages/"+strconv.FormatInt(n, 10))
	return nil
}

// changeSchedule replaces what a schedule is, and shows its voyage.
func (s *server) changeSchedule(w http.ResponseWriter, r *http.Request, by *asker) error {
	return s.withSchedule(w, r, by, func(n int64) error {
		c, err := scheduleFrom(r)
		if err != nil {
			return err
		}
		c.ID = n
		return s.Store.ChangeSchedule(r.Context(), s.Account, by.Actor, c)
	})
}

// actOnSchedule turns a schedule on or off, or removes it.
func (s *server) actOnSchedule(w http.ResponseWriter, r *http.Request, by *asker) error {
	return s.withSchedule(w, r, by, func(n int64) error {
		switch action := r.PathValue("action"); action {
		case "on", "off":
			return s.Store.EnableSchedule(r.Context(), s.Account, by.Actor, n, action == "on")
		case "remove":
			return s.Store.RemoveSchedule(r.Context(), s.Account, by.Actor, n)
		}
		return store.ErrNotFound
	})
}

// withSchedule makes a change of the schedule of a request, and shows its
// voyage. The store checks the rights, and writes down who has none.
func (s *server) withSchedule(w http.ResponseWriter, r *http.Request, by *asker, f func(schedule int64) error) error {
	n, err := id(r)
	if err != nil {
		return err
	}
	c, err := s.Store.ScheduleOf(r.Context(), s.Account, by.Actor, n) // before it is gone
	if err != nil && !errors.Is(err, store.ErrDenied) {
		return err
	}
	if err := f(n); err != nil {
		return err
	}
	s.to(w, r, "/voyages/"+strconv.FormatInt(c.Voyage, 10))
	return nil
}

// times is the part of the form that shows the next five times, as one types.
func (s *server) times(w http.ResponseWriter, r *http.Request, _ *asker) error {
	data := map[string]any{}
	spec, zone := strings.TrimSpace(r.FormValue("spec")), strings.TrimSpace(r.FormValue("zone"))
	times, err := store.ParseTimes(spec, zone)
	switch {
	case spec == "":
		data["Error"] = "The next times appear here."
	case err != nil:
		data["Error"] = err.Error()
	default:
		data["Zone"], data["Times"] = zone, times.Following(time.Now(), 5)
	}
	s.render(w, r, http.StatusOK, "schedule-edit", "times", data)
	return nil
}

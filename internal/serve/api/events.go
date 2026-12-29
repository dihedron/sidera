package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/dihedron/sidera/internal/serve/store"
)

type event struct {
	ID    string          `json:"id"`
	Event json.RawMessage `json:"event"` // as the engine wrote it
}

// events gives the events of a run: a part of them as JSON, or, if the program
// asks for that, all of them as they come.
func (s *server) events(w http.ResponseWriter, r *http.Request, by *store.Caller) error {
	q, err := query(r, "limit", "after")
	if err != nil {
		return err
	}
	n, err := limit(q)
	if err != nil {
		return err
	}
	x, err := s.runIn(r, by)
	if err != nil {
		return err
	}
	// a client that comes back to a stream says it in the header
	stream := strings.HasPrefix(r.Header.Get("Accept"), "text/event-stream")
	after := q.Get("after")
	if last := r.Header.Get("Last-Event-ID"); stream && last != "" {
		after = last
	}
	var from store.Place
	if after != "" {
		if from, err = store.ParsePlace(after); err != nil {
			return bad("invalid_query", "after: %v.", err)
		}
	}
	if stream {
		return s.stream(w, r, by, x, from)
	}
	events, err := s.Store.Events(r.Context(), s.Account, by.Actor, x.ID, from.Part, from.Seq, n+1)
	if err != nil {
		return seen(err)
	}
	more := len(events) > n
	events = events[:min(n, len(events))]
	out := list[event]{Items: []event{}}
	for _, e := range events {
		from = store.Place{Part: e.Part, Seq: e.Seq}
		out.Items = append(out.Items, event{from.String(), e.Event})
	}
	// x was read before the events: those of a run that was over are all there
	if more || !x.Over() {
		out.Next = from.String()
	}
	return s.ok(w, r, out)
}

// How long a stream is silent at most, and how often its token is looked at
// again.
const (
	alive   = 15 * time.Second
	recheck = 30 * time.Second
)

// stream sends the events of a run as they come, "state" with the run when
// its state changes, and "end" with the run at the end.
func (s *server) stream(w http.ResponseWriter, r *http.Request, by *store.Caller, x *store.Run, from store.Place) error {
	done := s.meter.follow(by.ID)
	if done == nil {
		return errFollowing
	}
	defer done()
	ctx := r.Context()
	w.Header().Set("Content-Type", "text/event-stream")
	out := http.NewResponseController(w)
	if err := out.Flush(); err != nil { // the client hears at once that it is heard
		return err
	}
	state, sent, checked := x.State, time.Now(), time.Now()
	gone := errors.New("nobody is there")
	err := s.Store.Follow(ctx, s.Account, by.Actor, x.ID, from, func(x *store.Run, events []store.Event, over bool) error {
		if time.Since(checked) >= s.recheck {
			if _, err := s.Store.Call(ctx, s.Account, bearer(r.Header), s.Source(r)); err != nil {
				return err
			}
			checked = time.Now()
		}
		var b bytes.Buffer
		for _, e := range events {
			fmt.Fprintf(&b, "id: %s\ndata: ", store.Place{Part: e.Part, Seq: e.Seq})
			var line bytes.Buffer // an event is on one line, whatever wrote it
			if err := json.Compact(&line, e.Event); err != nil {
				return err
			}
			b.Write(escaped(line.Bytes()))
			b.WriteString("\n\n")
		}
		tell := func(what string) error {
			raw, err := json.Marshal(s.runOf(r, x))
			fmt.Fprintf(&b, "event: %s\ndata: %s\n\n", what, escaped(raw))
			return err
		}
		if x.State != state && !over {
			state = x.State
			if err := tell("state"); err != nil {
				return err
			}
		}
		if over {
			if err := tell("end"); err != nil {
				return err
			}
		} else if b.Len() == 0 && time.Since(sent) >= alive {
			b.WriteString(": still here\n\n")
		}
		if b.Len() > 0 {
			if _, err := w.Write(b.Bytes()); err != nil || out.Flush() != nil {
				return gone
			}
			sent = time.Now()
		}
		return nil
	})
	if err != nil && !errors.Is(err, gone) && !errors.Is(err, store.ErrToken) && ctx.Err() == nil {
		// the headers are gone: the client comes back, and hears it then
		s.Log.ErrorContext(ctx, "the events of a run stop", "run", x.ID, "error", err)
	}
	return nil
}

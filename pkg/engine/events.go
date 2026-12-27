package engine

import "github.com/dihedron/sidera/internal/event"

// Event is an entry of the stream of a run, with its secrets masked. Its
// attributes belong to the run: do not change them.
type Event = event.Event

// EventType is the moment of a run that an event tells of.
type EventType = event.Type

// The types of events, in the order in which a run first has them.
const (
	RunStart   = event.RunStart
	FleetBuilt = event.FleetBuilt
	TaskStart  = event.TaskStart
	TaskEnd    = event.TaskEnd
	OpStart    = event.OpStart // an operation on a host, or on the controller
	OpEnd      = event.OpEnd
	Exec       = event.Exec // a script that ran on a host
	Log        = event.Log
	Warn       = event.Warn
	RunEnd     = event.RunEnd
)

// queued is how many events may wait for a handler before the run does.
const queued = 1024

// handler is a sink that calls a function in a goroutine of its own, so that
// a slow one does not hold up the hosts.
type handler struct {
	events chan Event
	done   chan struct{}
	err    error // the goroutine's, until done is closed
}

// handle passes events to f on a goroutine of its own, in order, so that a
// slow f does not slow the run until the queue is full. After an error of f
// the rest is dropped; the error is kept in the handler.
func handle(f func(Event) error) *handler {
	h := &handler{events: make(chan Event, queued), done: make(chan struct{})}
	go func() {
		defer close(h.done)
		for e := range h.events {
			if h.err == nil {
				h.err = f(e)
			}
		}
	}()
	return h
}

func (h *handler) Write(e Event) error {
	h.events <- e
	return nil
}

// Close waits until the function has had every event.
func (h *handler) Close() error {
	close(h.events)
	<-h.done
	return h.err
}

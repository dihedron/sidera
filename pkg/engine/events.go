package engine

import (
	"context"
	"fmt"
	"time"

	"github.com/dihedron/sidera/internal/event"
)

// Event is an entry of the stream of a run, with its secrets masked. Its
// attributes belong to the run: do not change them.
type Event = event.Event

// EventType is the moment of a run that an event tells of.
type EventType = event.Type

// The types of events, in the order in which a run first has them.
const (
	RunStart    = event.RunStart
	FleetBuilt  = event.FleetBuilt
	HostConnect = event.HostConnect // a connection to a host, with its key exchange
	TaskStart   = event.TaskStart
	TaskEnd     = event.TaskEnd
	OpStart     = event.OpStart // an operation on a host, or on the controller
	OpEnd       = event.OpEnd
	Script      = event.Script  // the text of a script, before the first Exec with its hash
	Exec        = event.Exec    // what ran on a host: a script, a file written or read
	Request     = event.Request // a request to a service, with its answer
	Log         = event.Log
	Warn        = event.Warn
	RunEnd      = event.RunEnd
)

// queued is how many events may wait for a handler before the run does.
const queued = 1024

// DefaultEventTimeout is how long one call of Run.Events may take, unless
// Run.EventTimeout says otherwise.
const DefaultEventTimeout = 30 * time.Second

// handler is a sink that calls a function in a goroutine of its own, so that
// a slow one does not hold up the hosts.
type handler struct {
	events chan Event
	done   chan struct{}
	err    error // the goroutine's, until done is closed
}

// handle passes events to f on a goroutine of its own, in order, so that a
// slow f does not slow the run until the queue is full. After an error of f,
// or a call that takes longer than timeout, the rest is dropped; the error is
// kept in the handler. A timeout of 0 is the default, a negative one is none.
func handle(ctx context.Context, timeout time.Duration, f func(context.Context, Event) error) *handler {
	if timeout == 0 {
		timeout = DefaultEventTimeout
	}
	ctx = context.WithoutCancel(ctx) // a run that is cancelled has events to tell of
	h := &handler{events: make(chan Event, queued), done: make(chan struct{})}
	go func() {
		defer close(h.done)
		for e := range h.events {
			if h.err == nil {
				h.err = call(ctx, timeout, f, e)
			}
		}
	}()
	return h
}

// call gives f one event and waits for it until the timeout. Go cannot stop a
// function: one that ignores its context is left behind and goes on alone,
// so the caller must not call it again.
func call(ctx context.Context, timeout time.Duration, f func(context.Context, Event) error, e Event) error {
	if timeout < 0 {
		return f(ctx, e)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- f(ctx, e) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return fmt.Errorf("the event handler took more than %s over event %d (%s), and gets no more: %w", timeout, e.Seq, e.Type, ctx.Err())
	}
}

func (h *handler) Write(e Event) error {
	h.events <- e
	return nil
}

// Close waits until the function has had every event, or has failed.
func (h *handler) Close() error {
	close(h.events)
	<-h.done
	return h.err
}

package worker

import (
	"context"
	"sync"
	"time"

	"github.com/dihedron/sidera/internal/serve/store"
)

const (
	senders   = 2               // notices that are sent at once
	noticed   = 2 * time.Second // between two looks for notices that are due
	offerings = time.Minute     // between two times that the pages hear of the channels
)

// Notifier sends notices: notice.Channels.
type Notifier interface {
	Known() []store.Channel
	// Send gives a reason for the pages, and an error for the log.
	Send(ctx context.Context, n *store.Notice) (why string, err error)
}

// tell sends the notices that are due, until ctx ends. It has nothing to do with
// the slots of runs: a mail server that does not answer keeps no run waiting.
func (o Options) tell(ctx context.Context, w *store.Worker) {
	if o.Notices == nil || len(o.Notices.Known()) == 0 {
		return
	}
	var names []string
	for _, c := range o.Notices.Known() {
		names = append(names, c.Name)
	}
	var all sync.WaitGroup
	all.Go(func() {
		for {
			if err := w.Offer(ctx, o.Account, o.Notices.Known()); err != nil && ctx.Err() == nil {
				o.Log.Error("the pages do not hear of the channels for notices", "error", err)
			}
			if !wait(ctx, offerings) {
				return
			}
		}
	})
	for range senders {
		all.Go(func() {
			for ctx.Err() == nil {
				n, err := w.NextNotice(ctx, o.Account, names)
				if err != nil && ctx.Err() == nil {
					o.Log.Error("notices are not sent", "error", err)
				}
				if n == nil {
					wait(ctx, noticed)
					continue
				}
				o.send(ctx, w, n)
			}
		})
	}
	all.Wait()
}

// send sends one notice and records what became of it. One that the end of the
// worker cuts short is sent by another worker, or by the next one.
func (o Options) send(ctx context.Context, w *store.Worker, n *store.Notice) {
	log := o.Log.With("notice", n.Key, "event", n.Event, "channel", n.Channel, "try", n.Tries)
	why, err := o.Notices.Send(ctx, n)
	if err != nil && ctx.Err() != nil {
		return
	}
	over, serr := w.Sent(context.WithoutCancel(ctx), o.Account, n, why)
	switch {
	case serr != nil:
		log.Error("what became of a notice is not recorded: it may be sent again", "error", serr)
	case err == nil:
		log.Info("a notice was sent")
	case over:
		log.Error("a notice was given up", "error", err)
	default:
		log.Warn("a notice was not sent, and will be tried again", "error", err)
	}
}

// wait waits for d; false: ctx has ended.
func wait(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

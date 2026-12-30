package worker

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/dihedron/sidera/internal/durability/dbos/dbostest"
	"github.com/dihedron/sidera/internal/serve/store"
	"github.com/jackc/pgx/v5"
)

// chat is a channel that does with a notice what do says.
type chat struct {
	do func(ctx context.Context, n *store.Notice) (string, error)

	mu  sync.Mutex
	got []store.Notice
}

func (c *chat) Known() []store.Channel { return []store.Channel{{Name: "chat", Kind: "slack"}} }

func (c *chat) Send(ctx context.Context, n *store.Notice) (string, error) {
	c.mu.Lock()
	c.got = append(c.got, *n)
	do := c.do
	c.mu.Unlock()
	return do(ctx, n)
}

func (c *chat) set(do func(ctx context.Context, n *store.Notice) (string, error)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.do = do
}

func (c *chat) all() []store.Notice {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]store.Notice{}, c.got...)
}

func fine(context.Context, *store.Notice) (string, error) { return "", nil }

// talking is a world with a worker that has the channel chat, and a rule that
// leads there.
type talking struct {
	*world
	chat *chat
	db   *pgx.Conn
	rule int64
	stop func()
}

func newTalking(t *testing.T, do func(context.Context, *store.Notice) (string, error)) *talking {
	w := &talking{world: newWorld(t), chat: &chat{do: do}}
	w.o.Notices = w.chat
	db, err := pgx.Connect(t.Context(), dbostest.Shared(t).URL())
	w.do(err)
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	w.db = db
	w.stop = w.work()
	w.do(waitFor(func() bool {
		all, err := w.s.Channels(t.Context(), w.account, w.admin)
		return err == nil && len(all) == 1
	}))
	w.rule, err = w.s.AddRule(t.Context(), w.account, w.admin, store.Rule{Events: []string{store.EventFailed}, Channel: "chat"})
	w.do(err)
	return w
}

// refuse has a run that is refused, which the rule is about.
func (w *talking) refuse() int64 {
	id := w.ask(store.Apply, map[string]string{"colour": "red"})
	w.until(id, store.Refused)
	return id
}

// sent waits for the last message of the rule to be in a state, after so many
// tries.
func (w *talking) sent(state string, tries int) store.Rule {
	w.t.Helper()
	var r store.Rule
	if err := waitFor(func() bool {
		var err error
		r, err = w.s.RuleOf(w.t.Context(), w.account, w.admin, w.rule)
		w.do(err)
		return r.LastState == state && len(w.chat.all()) >= tries
	}); err != nil {
		w.t.Fatalf("%v: %+v, want %s", err, r, state)
	}
	return r
}

// now makes what waits for its next try due, as if the time had passed.
func (w *talking) now(more string) {
	w.t.Helper()
	_, err := w.db.Exec(w.t.Context(), `UPDATE sidera_serve.notices SET next_at = now()`+more+` WHERE account = $1`, w.account)
	w.do(err)
}

// A run that fails is told of. What is not sent is tried again, with the same
// ID, and given up after a day.
func TestNotice(t *testing.T) {
	busy := func(context.Context, *store.Notice) (string, error) { return "it was too busy", errors.New("503") }
	w := newTalking(t, busy)
	run := w.refuse()
	if err := waitFor(func() bool {
		r, err := w.s.RuleOf(t.Context(), w.account, w.admin, w.rule)
		w.do(err)
		return r.LastState == "due" && r.LastError == "it was too busy"
	}); err != nil {
		t.Fatal(err)
	}
	w.chat.set(fine)
	w.now("")
	w.sent("sent", 2)
	got := w.chat.all()
	if len(got) != 2 || got[0].Key != got[1].Key || got[1].Tries != 2 || got[1].Run != run || got[1].Voyage != "deploy" || got[1].Event != store.EventFailed || got[1].State != store.Refused {
		t.Errorf("%+v", got)
	}

	w.chat.set(busy)
	w.do(w.s.TestRule(t.Context(), w.account, w.admin, w.rule))
	w.do(waitFor(func() bool { return len(w.chat.all()) == 3 }))
	w.do(waitFor(func() bool {
		var due bool
		w.do(w.db.QueryRow(t.Context(), `SELECT error <> '' FROM sidera_serve.notices WHERE account = $1 AND state = 'due'`, w.account).Scan(&due))
		return due
	}))
	w.now(", at = now() - interval '25 hours'")
	if r := w.sent("given up", 4); r.LastError != "it was too busy" || r.LastEvent != store.EventTest {
		t.Errorf("%+v", r)
	}
	if n, err := w.s.Unsent(t.Context(), w.account, w.admin); len(n) != 1 || err != nil {
		t.Errorf("given up: %+v, %v", n, err)
	}
}

// A worker that ends while it sends, or right after, leaves the notice to the
// next one: it comes twice, and not never.
func TestNoticeOfLostWorker(t *testing.T) {
	sending := make(chan struct{}, 1)
	w := newTalking(t, func(ctx context.Context, _ *store.Notice) (string, error) {
		sending <- struct{}{}
		<-ctx.Done()
		return "it did not answer in time", ctx.Err()
	})
	w.refuse()
	<-sending
	w.stop()
	if r := w.sent("due", 1); r.LastError != "" {
		t.Errorf("the end of the worker is no failure of the channel: %+v", r)
	}
	w.chat.set(fine)
	w.now("") // its minute is over
	w.work()
	w.sent("sent", 2)
	if got := w.chat.all(); got[0].Key != got[1].Key {
		t.Errorf("%+v", got)
	}
}

// What cannot be recorded is said in the log, and is no reason to stop.
func TestNoticesWithoutDatabase(t *testing.T) {
	w := newWorld(t)
	var log strings.Builder
	o := w.o
	o.Log = slog.New(slog.NewTextHandler(&log, nil))
	o.Notices = &chat{do: fine}
	s, err := w.s.Worker(t.Context())
	w.do(err)
	w.s.Close()
	o.send(t.Context(), s, &store.Notice{Key: "k", Channel: "chat"})
	if !strings.Contains(log.String(), "may be sent again") {
		t.Error(log.String())
	}
}

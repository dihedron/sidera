package store

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// noticed is a world with a rule for all events of the account, and one channel.
type noticed struct {
	*planned
	rule int64
}

func newNoticed(t *testing.T) *noticed {
	t.Helper()
	w := &noticed{planned: newPlanned(t)}
	want(t, "offer", w.worker(t).Offer(t.Context(), w.account, []Channel{{Name: "chat", Kind: "slack"}, {Name: "mail", Kind: SMTP, Domains: []string{"example.org"}}}), nil)
	w.rule = must[int64](t)(w.s.AddRule(t.Context(), w.account, w.admin, Rule{Channel: "chat", Events: w.all()}))
	return w
}

func (*noticed) all() (out []string) {
	for _, e := range NoticeEvents {
		out = append(out, e.Name)
	}
	return out
}

// sql changes what no function does, such as the time.
func (w *noticed) sql(statement string, args ...any) {
	w.t.Helper()
	if _, err := w.s.pool.Exec(w.t.Context(), statement, append([]any{w.account}, args...)...); err != nil {
		w.t.Fatal(err)
	}
}

// drain takes and sends all that is due, and gives "event>channel address".
func (w *noticed) drain() (out []string) {
	w.t.Helper()
	for {
		n := must[*Notice](w.t)(w.worker(w.t).NextNotice(w.t.Context(), w.account, []string{"chat", "mail"}))
		if n == nil {
			slices.Sort(out)
			return out
		}
		if !must[bool](w.t)(w.worker(w.t).Sent(w.t.Context(), w.account, n, "")) {
			w.t.Error("it was sent, and is not over")
		}
		out = append(out, strings.TrimSpace(n.Event+">"+n.Channel+" "+n.Address))
	}
}

// hour lets an hour pass, for the limit.
func (w *noticed) hour() {
	w.sql(`UPDATE told SET at = at - interval '1 hour' WHERE account = $1`)
}

// told checks what has been told since the last time.
func (w *noticed) told(what string, events ...string) {
	w.t.Helper()
	got := w.drain()
	for i, e := range events {
		events[i] = e + ">chat"
	}
	slices.Sort(events)
	if !slices.Equal(got, events) {
		w.t.Errorf("%s: told %q, want %q", what, got, events)
	}
	w.hour()
}

// ran asks for a run and takes it.
func (w *noticed) ran(mode string) *Job {
	w.t.Helper()
	must[int64](w.t)(w.s.Ask(w.t.Context(), w.account, w.admin, w.voyage, mode, nil))
	return must[*Job](w.t)(w.worker(w.t).Take(w.t.Context(), w.account))
}

// Every way that a run ends, waits or is left out, and what is told of it.
func TestWhatIsTold(t *testing.T) {
	w := newNoticed(t)
	ctx, s, k := t.Context(), w.s, w.worker(t)
	finish := func(j *Job, state string, changed int) {
		t.Helper()
		want(t, state, k.Finish(ctx, w.account, j.ID, state, "secret-in-an-error", changed, nil), nil)
	}
	for _, c := range []struct {
		mode, state string
		changed     int
		told        string
	}{
		{Apply, Succeeded, 0, EventSucceeded},
		{Apply, Failed, 0, EventFailed},
		{Simulate, Succeeded, 0, EventSucceeded}, // no application: nothing works again
		{Simulate, Succeeded, 2, EventDrift},     // and not that it succeeded, too
		{Apply, Succeeded, 1, EventRecovered},
		{Apply, Succeeded, 1, EventSucceeded},
		{Apply, Refused, 0, EventFailed},
		{Simulate, Aborted, 0, EventFailed},
		{Apply, Succeeded, 0, EventRecovered},
	} {
		finish(w.ran(c.mode), c.state, c.changed)
		w.told(fmt.Sprint(c), c.told)
	}

	// interrupted, resumed, and done
	j := w.ran(Apply)
	finish(j, Interrupted, 0)
	w.told("interrupted", EventStopped)
	want(t, "resume", s.Resume(ctx, w.account, w.admin, j.ID, false), nil)
	finish(must[*Job](t)(k.Take(ctx, w.account)), Succeeded, 0)
	w.told("resumed", EventSucceeded)

	// what a person ends tells nobody
	j = w.ran(Apply)
	want(t, "cancel", s.Cancel(ctx, w.account, w.admin, j.ID), nil)
	finish(j, Interrupted, 0)
	w.told("cancelled")
	want(t, "give up", s.GiveUp(ctx, w.account, w.admin, j.ID), nil)
	w.told("given up")
	must[int64](t)(s.Ask(ctx, w.account, w.admin, w.voyage, Apply, nil))
	want(t, "cancel", s.Cancel(ctx, w.account, w.admin, j.ID+1), nil)
	w.told("cancelled before it started")
	finish(w.ran(Apply), Succeeded, 0)
	w.told("after a cancelled one", EventSucceeded)

	// a question, a reminder of it, and no second one
	j = w.ran(Apply)
	q := RunQuestion{Step: "s", Message: "go on, with hunter2?", Asked: time.Now(), Until: time.Now().Add(time.Hour)}
	want(t, "wait", k.Wait(ctx, w.account, j.ID, q, 0, nil), nil)
	w.told("a question", EventWaiting)
	if n := must[int](t)(k.Remind(ctx, w.account)); n != 0 {
		t.Errorf("reminded of %d", n)
	}
	w.sql(`UPDATE runs SET question = jsonb_set(question, '{asked}', to_jsonb(now() - interval '4 hours')) WHERE account = $1 AND id = $2`, j.ID)
	for _, n := range []int{1, 0} {
		if got := must[int](t)(k.Remind(ctx, w.account)); got != n {
			t.Errorf("reminded of %d, want %d", got, n)
		}
	}
	w.told("a reminder", EventWaiting)
	want(t, "cancel", s.Cancel(ctx, w.account, w.admin, j.ID), nil)
	w.told("cancelled while it waited")

	// a time of a schedule
	w.sql(`UPDATE schedules SET spec = '0 0 29 2 *' WHERE account = $1`)
	w.due(2 * time.Hour)
	if came := must[*Came](t)(k.Come(ctx, w.account)); came == nil || came.Run != 0 {
		t.Fatalf("%+v", came)
	}
	w.told("too late", EventLeftOut)
	w.sql(`UPDATE schedules SET spec = '* * * * *' WHERE account = $1`)
	w.role(false)
	w.due(time.Second)
	w.come()
	w.told("not allowed", EventLeftOut)
	w.role(true)
	w.due(time.Second)
	w.come()
	w.told("asked for")
	w.due(time.Second)
	w.come() // the one before still waits
	w.told("the run before is not over")
	finish(must[*Job](t)(k.Take(ctx, w.account)), Failed, 0)
	n := must[*Notice](t)(k.NextNotice(ctx, w.account, []string{"chat"}))
	if n == nil || n.Event != EventFailed || n.Voyage != "deploy" || n.VoyageID != w.voyage || n.Project != "ops" || n.Schedule != "often" || n.Zone != "Europe/Rome" ||
		n.AskedBy != "clock" || n.Mode != Apply || n.State != Failed || n.Started == nil || n.Ended == nil || n.Until != nil || n.Held != 0 || n.Tries != 1 || len(n.Key) != 36 {
		t.Errorf("%+v", n)
	}
	if strings.Contains(fmt.Sprintf("%+v", n), "secret-in-an-error") {
		t.Error("it has the error of the run")
	}
}

// The run of a worker that is gone, and which is not started again.
func TestLostRunIsTold(t *testing.T) {
	w := newNoticed(t)
	gone := must[*Worker](t)(w.s.Worker(t.Context()))
	must[int64](t)(w.s.Ask(t.Context(), w.account, w.admin, w.voyage, Apply, nil))
	j := must[*Job](t)(gone.Take(t.Context(), w.account))
	gone.Close()
	for _, parts := range []int{1, maxParts} {
		w.sql(`UPDATE runs SET part = $3, state = 'running' WHERE account = $1 AND id = $2`, j.ID, parts)
		until := time.Now().Add(5 * time.Second) // the database notices that it is gone a moment later
		for must[int](t)(w.worker(t).Recover(t.Context(), w.account)) == 0 {
			if time.Now().After(until) {
				t.Fatal("it is not found")
			}
			time.Sleep(20 * time.Millisecond)
		}
		if parts == 1 {
			w.told("back in the queue")
		} else {
			w.told("lost for good", EventStopped)
		}
	}
}

func TestCommitIsTold(t *testing.T) {
	w := newNoticed(t)
	ctx, k := t.Context(), w.worker(t)
	project := must[int64](t)(w.s.AddGitProject(ctx, w.account, w.admin, "site", "https://git.example.org/site.git", "main"))
	found := func(commit string) {
		t.Helper()
		p := must[Project](t)(w.s.ProjectOf(ctx, w.account, w.admin, project))
		want(t, "found", k.Found(ctx, w.account, &p, &Revision{Commit: commit, MadeAt: time.Now(), Base: p.Approved}), nil)
	}
	found("c1")
	w.told("a commit", EventCommit)
	found("c1")
	w.told("the same")
	want(t, "no approval", w.s.SetApproval(ctx, w.account, w.admin, project, false), nil)
	found("c2")
	w.told("used at once")
}

// One place hears once, whatever leads to it; the limit counts what it does not
// hear.
func TestPlacesAndLimit(t *testing.T) {
	w := newNoticed(t)
	ctx, k := t.Context(), w.worker(t)
	add := func(r Rule) int64 { t.Helper(); return must[int64](t)(w.s.AddRule(ctx, w.account, w.admin, r)) }
	mail := add(Rule{Voyage: &w.voyage, Channel: "mail", Events: []string{EventFailed, EventRecovered}, Addresses: []string{"b@example.org", "A@Example.org", "b@example.org"}})
	add(Rule{Project: &w.project, Channel: "mail", Events: []string{EventSucceeded}, Addresses: []string{"a@example.org"}})
	other := must[int64](t)(w.s.AddProject(ctx, w.account, w.admin, "other", "/srv/other"))
	add(Rule{Project: &other, Channel: "mail", Events: w.all(), Addresses: []string{"nobody@example.org"}})
	end := func(state string) {
		t.Helper()
		want(t, state, k.Finish(ctx, w.account, w.ran(Apply).ID, state, "", 0, nil), nil)
	}
	check := func(what string, want ...string) {
		t.Helper()
		if got := w.drain(); !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", what, got, want)
		}
	}
	end(Failed)
	check("failed", "failed>chat", "failed>mail a@example.org", "failed>mail b@example.org")
	end(Failed)
	end(Failed)
	check("again within the hour")
	end(Succeeded)
	check("another event", "recovered>chat", "recovered>mail a@example.org", "recovered>mail b@example.org")
	w.hour()
	end(Failed)
	n := must[*Notice](t)(k.NextNotice(ctx, w.account, []string{"chat"}))
	if n == nil || n.Held != 2 {
		t.Errorf("after an hour: %+v", n)
	}
	w.hour()
	end(Failed)
	if n = must[*Notice](t)(k.NextNotice(ctx, w.account, []string{"chat"})); n == nil || n.Held != 0 {
		t.Errorf("after another: %+v", n)
	}

	r := must[Rule](t)(w.s.RuleOf(ctx, w.account, w.admin, mail))
	if !slices.Equal(r.Addresses, []string{"A@Example.org", "b@example.org"}) || r.LastEvent != EventFailed || r.LastState != "due" || r.VoyageOf != "deploy" || r.Gone {
		t.Errorf("%+v", r)
	}
	if of := must[[]Rule](t)(w.s.RulesOfVoyage(ctx, w.account, w.admin, w.voyage)); len(of) != 3 || of[0].ID != mail || of[2].ID != w.rule {
		t.Errorf("%+v", of)
	}

	// many runs that end at once wait for each other, and are all counted
	w.hour()
	w.drain()
	var jobs []*Job
	for range 8 {
		jobs = append(jobs, w.ran(Apply))
	}
	var all sync.WaitGroup
	for _, j := range jobs {
		all.Go(func() {
			if err := k.Finish(ctx, w.account, j.ID, Failed, "", 0, nil); err != nil {
				t.Error(err)
			}
		})
	}
	all.Wait()
	check("at once", "failed>chat", "failed>mail a@example.org", "failed>mail b@example.org")
	var held int
	if err := w.s.pool.QueryRow(ctx, `SELECT held FROM told WHERE account = $1 AND event = 'failed' AND channel = 'chat'`, w.account).Scan(&held); err != nil || held != 7 {
		t.Errorf("held %d, %v", held, err)
	}
}

func TestRules(t *testing.T) {
	w := newNoticed(t)
	ctx, s := t.Context(), w.s
	failed := []string{EventFailed}
	for text, r := range map[string]Rule{
		"at least one event":      {Channel: "chat", Events: []string{"test", "x"}},
		"choose a channel":        {Channel: "pager", Events: failed},
		"takes no addresses":      {Channel: "chat", Events: failed, Addresses: []string{"a@example.org"}},
		"want 1 to 10 addresses":  {Channel: "mail", Events: failed},
		"want an address such as": {Channel: "mail", Events: failed, Addresses: []string{"a b@example.org"}},
		"to example.org only":     {Channel: "mail", Events: failed, Addresses: []string{"a@evil.example"}},
		"an event of a project":   {Voyage: &w.voyage, Channel: "chat", Events: []string{EventCommit}},
		"for a voyage, for a pro": {Voyage: &w.voyage, Project: &w.project, Channel: "chat", Events: failed},
	} {
		if _, err := s.AddRule(ctx, w.account, w.admin, r); err == nil || !strings.Contains(err.Error(), text) {
			t.Errorf("%s: %v", text, err)
		}
	}
	good := Rule{ID: w.rule, Channel: "chat", Events: failed}
	w.grant(t, Operator, Account)
	_, err := s.AddRule(ctx, w.account, w.bob, good)
	want(t, "bob adds", err, ErrDenied)
	want(t, "bob changes", s.ChangeRule(ctx, w.account, w.bob, good), ErrDenied)
	want(t, "bob removes", s.RemoveRule(ctx, w.account, w.bob, w.rule), ErrDenied)
	want(t, "bob tests", s.TestRule(ctx, w.account, w.bob, w.rule), ErrDenied)
	_, err = s.Channels(ctx, w.account, w.bob)
	want(t, "bob's channels", err, ErrDenied)
	_, err = s.Rules(ctx, w.account, w.bob, Account)
	want(t, "bob's rules", err, ErrDenied)
	_, err = s.Unsent(ctx, w.account, w.bob)
	want(t, "bob's failures", err, ErrDenied)
	if of := must[[]Rule](t)(s.RulesOfVoyage(ctx, w.account, w.bob, w.voyage)); len(of) != 1 {
		t.Errorf("bob sees %+v", of)
	}

	want(t, "change", s.ChangeRule(ctx, w.account, w.admin, good), nil)
	want(t, "change none", s.ChangeRule(ctx, w.account, w.admin, Rule{ID: 1 << 40, Channel: "chat", Events: failed}), ErrNotFound)
	want(t, "test", s.TestRule(ctx, w.account, w.admin, w.rule), nil)
	if e := must[[]Entry](t)(s.Audit(ctx, w.account, w.admin, 0, 1))[0]; e.Action != "test rule" || e.Object != "rule for everything: failed to chat" {
		t.Errorf("%+v", e)
	}
	w.told("a test", EventTest)
	w.sql(`UPDATE channels SET seen_at = now() - interval '1 hour' WHERE account = $1`)
	if r := must[Rule](t)(s.RuleOf(ctx, w.account, w.admin, w.rule)); !r.Gone || r.LastEvent != EventTest || r.LastState != "sent" {
		t.Errorf("%+v", r)
	}
	want(t, "offer", w.worker(t).Offer(ctx, w.account, []Channel{{Name: "chat", Kind: "slack"}}), nil)
	for range MaxRules - 1 {
		must[int64](t)(s.AddRule(ctx, w.account, w.admin, good))
	}
	if _, err := s.AddRule(ctx, w.account, w.admin, good); err == nil || !strings.Contains(err.Error(), "20 rules already") {
		t.Errorf("%v", err)
	}
	must[int64](t)(s.AddRule(ctx, w.account, w.admin, Rule{Voyage: &w.voyage, Channel: "chat", Events: failed}))
	want(t, "remove", s.RemoveRule(ctx, w.account, w.admin, w.rule), nil)
	want(t, "remove again", s.RemoveRule(ctx, w.account, w.admin, w.rule), ErrNotFound)
	want(t, "remove the voyage", s.RemoveVoyage(ctx, w.account, w.admin, w.voyage), nil)
	if of := must[[]Rule](t)(s.Rules(ctx, w.account, w.admin, Account)); len(of) != MaxRules-1 {
		t.Errorf("%d rules", len(of))
	}
}

// Two workers never have the same notice, one that does not answer loses it, and
// one that nobody can send is given up.
func TestSending(t *testing.T) {
	w := newNoticed(t)
	ctx, k := t.Context(), w.worker(t)
	next := func() *Notice {
		t.Helper()
		return must[*Notice](t)(k.NextNotice(ctx, w.account, []string{"chat"}))
	}
	want(t, "test", w.s.TestRule(ctx, w.account, w.admin, w.rule), nil)
	if n := must[*Notice](t)(k.NextNotice(ctx, w.account, []string{"mail"})); n != nil {
		t.Errorf("of another channel: %+v", n)
	}
	var mu sync.Mutex
	var got []*Notice
	var all sync.WaitGroup
	for range 6 {
		all.Go(func() {
			n, err := k.NextNotice(ctx, w.account, []string{"chat"})
			if err != nil {
				t.Error(err)
			}
			if n != nil {
				mu.Lock()
				got = append(got, n)
				mu.Unlock()
			}
		})
	}
	all.Wait()
	if len(got) != 1 {
		t.Fatalf("%d workers have it", len(got))
	}
	first := got[0]
	w.sql(`UPDATE notices SET next_at = now() WHERE account = $1`) // a minute has passed
	second := next()
	if second == nil || second.Key != first.Key || second.Tries != 2 {
		t.Fatalf("%+v", second)
	}
	if !must[bool](t)(k.Sent(ctx, w.account, first, "too late")) {
		t.Error("the first worker still has it")
	}
	if must[bool](t)(k.Sent(ctx, w.account, second, "no luck")) || next() != nil {
		t.Error("it is over, or due at once")
	}
	if n := must[[]Unsent](t)(w.s.Unsent(ctx, w.account, w.admin)); len(n) != 0 {
		t.Errorf("%+v unsent", n)
	}
	w.sql(`UPDATE notices SET next_at = now(), at = now() - interval '23 hours 30 minutes', tries = 9 WHERE account = $1`)
	if !must[bool](t)(k.Sent(ctx, w.account, next(), "no luck")) {
		t.Error("it is not over after a day")
	}
	r := must[Rule](t)(w.s.RuleOf(ctx, w.account, w.admin, w.rule))
	if n := must[[]Unsent](t)(w.s.Unsent(ctx, w.account, w.admin)); len(n) != 1 || n[0].Error != "no luck" || r.LastState != "given up" || r.LastError != "no luck" {
		t.Errorf("%+v unsent, %+v", n, r)
	}

	// nobody has the channel
	want(t, "test", w.s.TestRule(ctx, w.account, w.admin, w.rule), nil)
	want(t, "tidy", k.Tidy(ctx, w.account), nil)
	w.sql(`UPDATE notices SET at = now() - interval '25 hours', next_at = now() - interval '25 hours' WHERE account = $1 AND state = 'due'`)
	want(t, "tidy", k.Tidy(ctx, w.account), nil)
	if r := must[Rule](t)(w.s.RuleOf(ctx, w.account, w.admin, w.rule)); r.LastState != "given up" || r.LastError != "no worker has the channel" {
		t.Errorf("%+v", r)
	}
	w.sql(`UPDATE notices SET at = now() - interval '31 days' WHERE account = $1`)
	want(t, "tidy", k.Tidy(ctx, w.account), nil)
	if r := must[Rule](t)(w.s.RuleOf(ctx, w.account, w.admin, w.rule)); r.LastAt != nil {
		t.Errorf("%+v", r)
	}
	for tries, want := range map[int]time.Duration{0: time.Minute, 1: time.Minute, 2: 5 * time.Minute, 3: 15 * time.Minute, 4: time.Hour, 30: time.Hour} {
		if got := again(tries); got != want {
			t.Errorf("after %d tries: %s", tries, got)
		}
	}
}

func TestCheckAddress(t *testing.T) {
	for _, good := range []string{"a@example.org", "first.last+sidera@mail.example.org", "O'Neil@EXAMPLE.org"} {
		if err := CheckAddress(good); err != nil {
			t.Error(err)
		}
	}
	for _, bad := range []string{"", "a", "a@", "@b", "a@b@c", "a b@c", "a@b\r\nBcc: x@y", "<a@b>", `"a"@b`, "é@b", "a@b,c@d", "a@.b", "a@b.", "a@[127.0.0.1]", strings.Repeat("a", 65) + "@b", "a@" + strings.Repeat("b", 254)} {
		if CheckAddress(bad) == nil {
			t.Errorf("%q is taken", bad)
		}
	}
	if !InDomains("a@Example.ORG", []string{"x", "example.org"}) || InDomains("a@sub.example.org", []string{"example.org"}) || InDomains("a@example.org", nil) {
		t.Error("the domains")
	}
}

// Whatever is taken has no part that a mail server or a header would read as
// something else.
func FuzzCheckAddress(f *testing.F) {
	for _, s := range []string{"a@example.org", "a@b\r\nBcc: x@y", "<a@b>", "a@b,c@d"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if CheckAddress(s) == nil && (strings.ContainsAny(s, " \t\r\n\x00<>,;:\"\\()[]") || strings.Count(s, "@") != 1 || len(s) > 254) {
			t.Errorf("%q is taken", s)
		}
	})
}

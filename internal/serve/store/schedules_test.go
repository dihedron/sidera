package store

import (
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// planned is a world with a program that may run its voyage each minute.
type planned struct {
	*world
	t       *testing.T
	program int64
	c       Schedule
}

func newPlanned(t *testing.T) *planned {
	t.Helper()
	w := &planned{world: newWorld(t), t: t}
	w.program = must[int64](t)(w.s.AddProgram(t.Context(), w.account, w.admin, "clock"))
	w.role(true)
	w.c = Schedule{Voyage: w.voyage, Name: "often", Spec: "* * * * *", Zone: "Europe/Rome", Mode: Apply, Params: map[string]string{"release": "1.4"}, Program: w.program, Late: 60}
	w.c.ID = must[int64](t)(w.s.AddSchedule(t.Context(), w.account, w.admin, w.c))
	return w
}

// role gives the program the right to run the voyage, or takes it back.
func (w *planned) role(has bool) {
	w.t.Helper()
	change := w.s.Revoke
	if has {
		change = w.s.Grant
	}
	want(w.t, "role", change(w.t.Context(), w.account, w.admin, Subject{User: w.program}, Operator, Object{Kind: OfVoyage, ID: w.voyage}), nil)
}

// due has the time of the schedule come, some time ago.
func (w *planned) due(ago time.Duration) {
	w.t.Helper()
	if _, err := w.s.pool.Exec(w.t.Context(), `UPDATE schedules SET next_at = now() - $3 * interval '1 second' WHERE account = $1 AND id = $2`, w.account, w.c.ID, ago.Seconds()); err != nil {
		w.t.Fatal(err)
	}
}

// come is what a time that has come does; it is over afterwards.
func (w *planned) come() (*Came, Schedule) {
	w.t.Helper()
	came := must[*Came](w.t)(w.worker(w.t).Come(w.t.Context(), w.account))
	if came == nil {
		w.t.Fatal("no time has come")
	}
	if again := must[*Came](w.t)(w.worker(w.t).Come(w.t.Context(), w.account)); again != nil {
		w.t.Fatalf("it came twice: %+v", again)
	}
	c := must[Schedule](w.t)(w.s.ScheduleOf(w.t.Context(), w.account, w.admin, w.c.ID))
	if c.NextAt == nil || !c.NextAt.After(time.Now().Add(-time.Second)) || c.NextAt.After(time.Now().Add(time.Minute+time.Second)) || c.LastAt == nil {
		w.t.Fatalf("after it came: next %v, last %v", c.NextAt, c.LastAt)
	}
	return came, c
}

// left checks that a time that has come starts nothing, and says why.
func (w *planned) left(what, why, result string) {
	w.t.Helper()
	came, c := w.come()
	if came.Run != 0 || c.LastRun != nil || !strings.Contains(c.LastNote, why) || came.Why != c.LastNote {
		w.t.Errorf("%s: %+v, %+v", what, came, c)
	}
	e := must[[]Entry](w.t)(w.s.Audit(w.t.Context(), w.account, w.admin, 0, 1))[0]
	if e.Actor != "clock" || e.Source != "schedule" || e.Action != "leave out" || !strings.Contains(e.Object, "schedule often of voyage deploy: ") || !strings.Contains(e.Object, why) || e.Result != result {
		w.t.Errorf("%s: %+v", what, e)
	}
}

func TestSchedule(t *testing.T) {
	w := newPlanned(t)
	ctx, s := t.Context(), w.s
	if came, err := w.worker(t).Come(ctx, w.account); came != nil || err != nil {
		t.Fatalf("before its time: %+v, %v", came, err)
	}
	w.due(time.Second)
	came, c := w.come()
	if came.Why != "" || c.LastRun == nil || *c.LastRun != came.Run || c.LastNote != "" {
		t.Fatalf("%+v, %+v", came, c)
	}
	r := must[*Run](t)(s.Run(ctx, w.account, w.admin, came.Run))
	if r.State != Queued || r.Mode != Apply || r.Params["release"] != "1.4" || r.Params["env"] != "prod" || r.AskedBy != w.program || r.AskedName != "clock" || r.Schedule != "often" || r.ScheduleID == nil || *r.ScheduleID != w.c.ID {
		t.Errorf("%+v", r)
	}
	if e := must[[]Entry](t)(s.Audit(ctx, w.account, w.admin, 0, 1))[0]; e.Actor != "clock" || e.Action != Apply || e.Object != "schedule often of voyage deploy" || e.Result != "ok" {
		t.Errorf("%+v", e)
	}
	if found := must[[]Run](t)(s.Runs(ctx, w.account, w.admin, RunFilter{Text: "OFTEN", Limit: 5})); len(found) != 1 {
		t.Errorf("found by its schedule: %+v", found)
	}

	// the run before is not over
	w.due(time.Second)
	w.left("queued", "is queued", "ok")
	j := must[*Job](t)(w.worker(t).Take(ctx, w.account))
	w.due(time.Second)
	w.left("running", "is running", "ok")
	want(t, "interrupt", w.worker(t).Finish(ctx, w.account, j.ID, Interrupted, "", 0, nil), nil)
	w.due(time.Second)
	w.left("interrupted", "is interrupted", "ok")
	want(t, "resume", s.Resume(ctx, w.account, w.admin, j.ID, false), nil)
	must[*Job](t)(w.worker(t).Take(ctx, w.account))
	want(t, "fail", w.worker(t).Finish(ctx, w.account, j.ID, Failed, "", 0, nil), nil)
	w.due(time.Second)
	came, _ = w.come()
	if came.Run == 0 {
		t.Errorf("a failed run stops its schedule: %+v", came)
	}

	// an interrupted one that nobody will resume
	want(t, "give up what waits", s.GiveUp(ctx, w.account, w.admin, came.Run), ErrState)
	must[*Job](t)(w.worker(t).Take(ctx, w.account))
	want(t, "interrupt", w.worker(t).Finish(ctx, w.account, came.Run, Interrupted, "cut short", 0, nil), nil)
	want(t, "a stranger gives it up", s.GiveUp(ctx, w.account, w.bob, came.Run), ErrDenied)
	want(t, "give it up", s.GiveUp(ctx, w.account, w.admin, came.Run), nil)
	want(t, "resume it", s.Resume(ctx, w.account, w.admin, came.Run, false), ErrState)
	if r := must[*Run](t)(s.Run(ctx, w.account, w.admin, came.Run)); r.State != Aborted || r.Message != "given up by admin; before that: cut short" {
		t.Errorf("%+v", r)
	}
	w.due(time.Second)
	if came, _ = w.come(); came.Run == 0 {
		t.Errorf("a run that was given up stops its schedule: %+v", came)
	}

	// its runs stay without it, and it goes with its voyage
	want(t, "remove", s.RemoveSchedule(ctx, w.account, w.admin, w.c.ID), nil)
	want(t, "remove again", s.RemoveSchedule(ctx, w.account, w.admin, w.c.ID), ErrNotFound)
	if r := must[*Run](t)(s.Run(ctx, w.account, w.admin, j.ID)); r.Schedule != "often" {
		t.Errorf("%+v", r)
	}
	must[int64](t)(s.AddSchedule(ctx, w.account, w.admin, w.c))
	want(t, "remove the voyage", s.RemoveVoyage(ctx, w.account, w.admin, w.voyage), nil)
	if left := must[[]Schedule](t)(s.SchedulesOf(ctx, w.account, w.admin, w.program)); len(left) != 0 {
		t.Errorf("%+v", left)
	}
}

// A time that is refused starts nothing, says why, and the next one is right.
func TestScheduleRefused(t *testing.T) {
	w := newPlanned(t)
	ctx, s := t.Context(), w.s
	w.role(false)
	w.due(time.Second)
	w.left("no role", "has lost the role", "denied")
	w.role(true)
	want(t, "disable", s.SetDisabled(ctx, w.account, w.admin, w.program, true), nil)
	w.due(time.Second)
	w.left("disabled", "clock is disabled", "denied")
	want(t, "enable", s.SetDisabled(ctx, w.account, w.admin, w.program, false), nil)

	v := must[Voyage](t)(s.VoyageOf(ctx, w.account, w.admin, w.voyage))
	v.Params = map[string]string{"release": "1.5"}
	want(t, "change", s.ChangeVoyage(ctx, w.account, w.admin, v), nil)
	w.due(time.Second)
	w.left("a value that the voyage sets now", "the voyage sets the parameter release", "failed")
	v.Params = nil
	v.Project = must[int64](t)(s.AddGitProject(ctx, w.account, w.admin, "git", "https://git.example.org/ops.git", "main"))
	want(t, "change", s.ChangeVoyage(ctx, w.account, w.admin, v), nil)
	w.due(time.Second)
	w.left("no commit", ErrNoCommit.Error(), "failed")
	v.Project = w.project
	want(t, "change", s.ChangeVoyage(ctx, w.account, w.admin, v), nil)

	// a right that goes between the request and the start
	w.due(time.Second)
	came, _ := w.come()
	w.role(false)
	if j := must[*Job](t)(w.worker(t).Take(ctx, w.account)); j != nil {
		t.Errorf("%+v", j)
	}
	if r := must[*Run](t)(s.Run(ctx, w.account, w.admin, came.Run)); r.State != Refused {
		t.Errorf("%+v", r)
	}
}

func TestScheduleLate(t *testing.T) {
	w := newPlanned(t)
	ctx, s := t.Context(), w.s
	end := func(came *Came) {
		t.Helper()
		if came.Run == 0 {
			t.Fatalf("%+v", came)
		}
		want(t, "cancel", s.Cancel(ctx, w.account, w.admin, came.Run), nil)
	}
	w.due(50 * time.Minute)
	came, c := w.come()
	if end(came); time.Since(*c.LastAt) < 49*time.Minute {
		t.Errorf("the time that came: %v", c.LastAt)
	}
	// that one is too late, but others have passed since
	w.due(3 * time.Hour)
	came, c = w.come()
	if end(came); time.Since(*c.LastAt) > 61*time.Minute {
		t.Errorf("the time that came: %v", c.LastAt)
	}
	// twice a day at most, neither within the minute that it may be late
	now := time.Now().UTC().Add(5 * time.Hour)
	w.c.Spec, w.c.Zone, w.c.Late = now.Format("4 15")+" * * *", "UTC", 1
	want(t, "change", s.ChangeSchedule(ctx, w.account, w.admin, w.c), nil)
	w.due(2 * time.Minute)
	came = must[*Came](t)(w.worker(t).Come(ctx, w.account))
	if came == nil || came.Run != 0 || !strings.Contains(came.Why, "left out: no worker looked at it for 2m0s") {
		t.Errorf("%+v", came)
	}

	// what passes while it is off starts nothing
	want(t, "off", s.EnableSchedule(ctx, w.account, w.admin, w.c.ID, false), nil)
	if c := must[Schedule](t)(s.ScheduleOf(ctx, w.account, w.admin, w.c.ID)); c.Enabled || c.NextAt != nil {
		t.Errorf("%+v", c)
	}
	want(t, "change", s.ChangeSchedule(ctx, w.account, w.admin, w.c), nil)
	if c := must[Schedule](t)(s.ScheduleOf(ctx, w.account, w.admin, w.c.ID)); c.Enabled || c.NextAt != nil {
		t.Errorf("a change turned it on: %+v", c)
	}
	want(t, "on", s.EnableSchedule(ctx, w.account, w.admin, w.c.ID, true), nil)
	if c := must[Schedule](t)(s.ScheduleOf(ctx, w.account, w.admin, w.c.ID)); !c.Enabled || c.NextAt == nil || !c.NextAt.After(time.Now()) {
		t.Errorf("%+v", c)
	}
}

// Several workers and one schedule: a time comes once.
func TestScheduleOnce(t *testing.T) {
	w := newPlanned(t)
	ctx := t.Context()
	workers := make([]*Worker, 4)
	for i := range workers {
		workers[i] = must[*Worker](t)(w.s.Worker(ctx))
		defer workers[i].Close()
	}
	for range 50 {
		w.due(time.Second)
		var (
			wg   sync.WaitGroup
			mu   sync.Mutex
			runs []int64
		)
		for _, x := range workers {
			wg.Go(func() {
				came, err := x.Come(ctx, w.account)
				if err != nil {
					t.Error(err)
				}
				if came != nil {
					mu.Lock()
					defer mu.Unlock()
					runs = append(runs, came.Run)
				}
			})
		}
		wg.Wait()
		if len(runs) != 1 || runs[0] == 0 {
			t.Fatalf("%v", runs)
		}
		want(t, "cancel", w.s.Cancel(ctx, w.account, w.admin, runs[0]), nil)
	}
}

func TestSchedulesOfWhom(t *testing.T) {
	w := newPlanned(t)
	ctx, s := t.Context(), w.s
	// whoever sees the voyage sees them, and only an administrator of
	// everything changes them
	_, err := s.Schedules(ctx, w.account, w.bob, w.voyage)
	want(t, "a stranger", err, ErrDenied)
	w.grant(t, Administrator, Object{Kind: OfVoyage, ID: w.voyage})
	w.grant(t, Operator, Account)
	if seen := must[[]Schedule](t)(s.Schedules(ctx, w.account, w.bob, w.voyage)); len(seen) != 1 || seen[0].ProgramName != "clock" || seen[0].VoyageName != "deploy" {
		t.Errorf("%+v", seen)
	}
	_, err = s.AddSchedule(ctx, w.account, w.bob, w.c)
	want(t, "add", err, ErrDenied)
	want(t, "change", s.ChangeSchedule(ctx, w.account, w.bob, w.c), ErrDenied)
	want(t, "turn off", s.EnableSchedule(ctx, w.account, w.bob, w.c.ID, false), ErrDenied)
	want(t, "remove", s.RemoveSchedule(ctx, w.account, w.bob, w.c.ID), ErrDenied)
	for _, e := range must[[]Entry](t)(s.Audit(ctx, w.account, w.admin, 0, 4)) {
		if e.Actor != "bob" || e.Result != "denied" || !strings.Contains(e.Action, "schedule") {
			t.Errorf("%+v", e)
		}
	}
	_, err = s.SchedulesOf(ctx, w.account, w.bob, w.program)
	want(t, "those of a program", err, ErrDenied)
	want(t, "another account", s.RemoveSchedule(ctx, "another", Server(), w.c.ID), ErrNotFound)

	for what, change := range map[string]func(*Schedule){
		"two of one name":     func(*Schedule) {},
		"a name":              func(c *Schedule) { c.Name = "" },
		"times":               func(c *Schedule) { c.Spec = "0 0 30 2 *" },
		"a zone":              func(c *Schedule) { c.Zone = "Nowhere" },
		"a mode":              func(c *Schedule) { c.Mode = "destroy" },
		"never late":          func(c *Schedule) { c.Late = 0 },
		"too late":            func(c *Schedule) { c.Late = MaxLate + 1 },
		"a person":            func(c *Schedule) { c.Program = w.admin.ID },
		"a value it sets":     func(c *Schedule) { c.Params = map[string]string{"env": "test"} },
		"a secret as text":    func(c *Schedule) { c.Params = map[string]string{"db_password": "hunter2"} },
		"no voyage":           func(c *Schedule) { c.Voyage = 0 },
		"a program of nobody": func(c *Schedule) { c.Program = must[int64](t)(s.AddProgram(ctx, w.account, w.admin, "idle")) },
	} {
		c := w.c
		change(&c)
		if what != "two of one name" && what != "a name" {
			c.Name = "another"
		}
		if _, err := s.AddSchedule(ctx, w.account, w.admin, c); err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: %v", what, err)
		}
	}
	for i := range MaxSchedules {
		w.c.Name = strings.Repeat("x", i+1)
		_, err = s.AddSchedule(ctx, w.account, w.admin, w.c)
	}
	if err == nil || !strings.Contains(err.Error(), "at most 20") {
		t.Errorf("one more: %v", err)
	}
}

// What asked for a run, and with which groups, as a SPIRE agent hears it.
func TestWhatAsked(t *testing.T) {
	p := newPlanned(t)
	w, ctx := p.world, t.Context()
	w.grant(t, Operator, Object{Kind: OfVoyage, ID: w.voyage})
	group := func(name string, users ...int64) {
		g := must[int64](t)(w.s.AddGroup(ctx, w.account, w.admin, Local, name))
		for _, u := range users {
			want(t, "member", w.s.SetMember(ctx, w.account, w.admin, g, u, true), nil)
		}
	}
	group("ops", w.bob.ID, w.admin.ID)
	group("night", w.bob.ID)
	take := func(what, trigger string, groups ...string) *Job {
		t.Helper()
		j := must[*Job](t)(w.worker(t).Take(ctx, w.account))
		if j == nil || j.Trigger != trigger || !slices.Equal(j.Groups, groups) || j.ProjectName != "ops" {
			t.Fatalf("%s: %+v", what, j)
		}
		return j
	}
	must[int64](t)(w.s.Ask(ctx, w.account, w.bob, w.voyage, Apply, nil))
	j := take("bob asks", ByPerson, "local/night", "local/ops")
	want(t, "finish", w.worker(t).Finish(ctx, w.account, j.ID, Interrupted, "", 0, nil), nil)
	want(t, "resume", w.s.Resume(ctx, w.account, w.admin, j.ID, false), nil)
	take("another person resumes it", ByPerson, "local/ops")

	must[int64](t)(w.s.Ask(ctx, w.account, Actor{ID: p.program, Name: "clock"}, w.voyage, Apply, nil))
	take("a program asks", ByProgram)
	p.due(time.Second)
	p.come()
	take("a schedule asks", BySchedule)
}

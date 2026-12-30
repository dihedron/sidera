package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// The events that people can be told of (.specs/sidera-serve-notices.md §5).
const (
	EventFailed    = "failed"
	EventStopped   = "stopped"
	EventWaiting   = "waiting"
	EventRecovered = "recovered"
	EventLeftOut   = "left out"
	EventCommit    = "commit"
	EventDrift     = "drift"
	EventSucceeded = "succeeded"
	EventTest      = "test" // of a rule, by a person: in no rule
)

// NoticeEvent is an event for a rule to choose.
type NoticeEvent struct {
	Name, Text string
	Default    bool // in a new rule
}

// NoticeEvents are all of them.
var NoticeEvents = []NoticeEvent{
	{EventFailed, "A run failed, ran out of time, or was refused when it was to start", true},
	{EventStopped, "A run was interrupted, and a person has to resume it or give it up", true},
	{EventWaiting, "A run waits for the answer of a person", true},
	{EventRecovered, "An application succeeded, after the one before it did not", true},
	{EventLeftOut, "A time of a schedule passed without a run", true},
	{EventCommit, "A new commit of a project waits for approval", true},
	{EventDrift, "A simulation found something to change", false},
	{EventSucceeded, "A run succeeded", false},
}

const (
	// MaxRules is how many a voyage, a project or the account may have.
	MaxRules = 20
	// MaxAddresses is how many a rule may have.
	MaxAddresses = 10
	// noticesFor is how long notices are kept.
	noticesFor = 30 * 24 * time.Hour
	// giveUp is how long after an event nobody tries to tell of it any more.
	giveUp = 24 * time.Hour
	// lease is how long a worker has to send a notice, before another does.
	lease = time.Minute
	// channelFor is how long a channel is there after a worker last said so:
	// they do so more often.
	channelFor = 5 * time.Minute
)

// SMTP is the kind of the channels for e-mail, the only ones with addresses.
const SMTP = "smtp"

// Channel is a way out for notices, as far as the pages know it.
type Channel struct {
	Name, Kind string
	Domains    []string // of e-mail: where it may go
}

// Mail tells whether the rules of the channel have addresses.
func (c Channel) Mail() bool { return c.Kind == SMTP }

// CheckAddress refuses what is no plain address of e-mail. It takes less than
// the standard does: no quotes, no comments, no address literals, ASCII only.
func CheckAddress(address string) error {
	local, domain, ok := strings.Cut(address, "@")
	good := ok && len(address) <= 254 && local != "" && len(local) <= 64 && !strings.HasPrefix(domain, ".") && !strings.HasPrefix(domain, "-") && strings.Trim(domain, ".") == domain && domain != ""
	for _, c := range local {
		good = good && (c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune(".!#$%&'*+/=?^_`{|}~-", c))
	}
	for _, c := range domain {
		good = good && (c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '-')
	}
	if !good {
		return fmt.Errorf("%q: want an address such as ops@example.org", address)
	}
	return nil
}

// InDomains tells whether the domain of an address is one of domains.
func InDomains(address string, domains []string) bool {
	_, domain, _ := strings.Cut(address, "@")
	return slices.ContainsFunc(domains, func(d string) bool { return strings.EqualFold(d, domain) })
}

// Rule says what goes where: which events of a voyage, of the voyages of a
// project, or of all, to which channel.
type Rule struct {
	ID        int64
	Voyage    *int64
	Project   *int64
	Events    []string
	Channel   string
	Addresses []string // of e-mail; else none
	VoyageOf  string   // the name of Voyage; "" for none
	ProjectOf string
	Gone      bool // no worker has the channel
	// The last message: none if LastAt is nil.
	LastEvent string
	LastAt    *time.Time
	LastState string // due, sent or given up
	LastError string
}

const ruleQuery = `SELECT r.id, r.voyage_id, r.project_id, r.events, r.channel, r.addresses, coalesce(v.name, ''), coalesce(p.name, ''),
		NOT EXISTS (SELECT 1 FROM channels c WHERE c.account = r.account AND c.name = r.channel AND c.seen_at > now() - $2::interval),
		coalesce(n.event, ''), n.at, coalesce(n.state, ''), coalesce(n.error, '')
	FROM rules r LEFT JOIN voyages v ON v.account = r.account AND v.id = r.voyage_id LEFT JOIN projects p ON p.account = r.account AND p.id = r.project_id
		LEFT JOIN LATERAL (SELECT x.event, x.at, x.state, x.error FROM notices x WHERE x.account = r.account AND x.rules @> ARRAY[r.id] ORDER BY x.id DESC LIMIT 1) n ON true
	WHERE r.account = $1 `

// String is what the rule is for, in the audit log.
func (r *Rule) String() string {
	on := "everything"
	switch {
	case r.Voyage != nil:
		on = fmt.Sprintf("voyage %d", *r.Voyage)
	case r.Project != nil:
		on = fmt.Sprintf("project %d", *r.Project)
	}
	return fmt.Sprintf("rule for %s: %s to %s", on, strings.Join(r.Events, ", "), strings.TrimSpace(r.Channel+" "+strings.Join(r.Addresses, ", ")))
}

func rules(rows pgx.Rows, err error) ([]Rule, error) {
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Rule])
}

// Rules are those that count for o, for whoever may see it: its own, and those
// from above. Those of the account alone are for its administrators.
func (s *Store) Rules(ctx context.Context, account string, by Actor, o Object) ([]Rule, error) {
	action := See
	if o.Kind == OfAccount {
		action = Administer
	}
	project, voyage := o.Project, int64(0)
	switch o.Kind {
	case OfProject:
		project = o.ID
	case OfVoyage:
		voyage = o.ID
	}
	if err := s.Allowed(ctx, account, by, action, o); err != nil {
		return nil, err
	}
	return rules(s.pool.Query(ctx, ruleQuery+`AND (r.voyage_id = $3 OR r.project_id = $4 OR r.voyage_id IS NULL AND r.project_id IS NULL)
		ORDER BY r.voyage_id NULLS LAST, r.project_id NULLS LAST, r.id`, account, channelFor, voyage, project))
}

// RulesOfVoyage are those that count for a voyage.
func (s *Store) RulesOfVoyage(ctx context.Context, account string, by Actor, voyage int64) ([]Rule, error) {
	v, err := s.VoyageOf(ctx, account, by, voyage)
	if err != nil {
		return nil, err
	}
	return s.Rules(ctx, account, by, v.object())
}

// RuleOf is one of them, to change it.
func (s *Store) RuleOf(ctx context.Context, account string, by Actor, id int64) (Rule, error) {
	if err := s.Allowed(ctx, account, by, Administer, Account); err != nil {
		return Rule{}, err
	}
	all, err := rules(s.pool.Query(ctx, ruleQuery+`AND r.id = $3`, account, channelFor, id))
	if err == nil && len(all) == 0 {
		err = ErrNotFound
	}
	if err != nil {
		return Rule{}, err
	}
	return all[0], nil
}

// Channels are those that some worker has, for whoever may make rules.
func (s *Store) Channels(ctx context.Context, account string, by Actor) ([]Channel, error) {
	if err := s.Allowed(ctx, account, by, Administer, Account); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT name, kind, domains FROM channels WHERE account = $1 AND seen_at > now() - $2::interval ORDER BY name`, account, channelFor)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Channel])
}

// checkRule refuses a rule that could send nothing, or to where its channel may
// not. It puts what it keeps in order.
func (s *Store) checkRule(ctx context.Context, account string, by Actor, r *Rule) error {
	if r.Voyage != nil && r.Project != nil {
		return errors.New("a rule is for a voyage, for a project or for everything")
	}
	var events []string
	for _, e := range NoticeEvents {
		if slices.Contains(r.Events, e.Name) {
			events = append(events, e.Name)
		}
	}
	if len(events) == 0 {
		return errors.New("choose at least one event")
	}
	if r.Voyage != nil && slices.Equal(events, []string{EventCommit}) {
		return errors.New("a commit is an event of a project, not of a voyage")
	}
	r.Events = events
	all, err := s.Channels(ctx, account, by)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(all, func(c Channel) bool { return c.Name == r.Channel })
	if i < 0 {
		return errors.New("choose a channel that a worker has")
	}
	c := all[i]
	slices.Sort(r.Addresses)
	r.Addresses = slices.Compact(r.Addresses)
	switch {
	case !c.Mail() && len(r.Addresses) > 0:
		return fmt.Errorf("the channel %s has its place in the configuration: it takes no addresses", c.Name)
	case !c.Mail():
		r.Addresses = []string{} // not NULL
		return nil
	case len(r.Addresses) == 0 || len(r.Addresses) > MaxAddresses:
		return fmt.Errorf("want 1 to %d addresses", MaxAddresses)
	}
	for _, a := range r.Addresses {
		if err := CheckAddress(a); err != nil {
			return err
		}
		if !InDomains(a, c.Domains) {
			return fmt.Errorf("the channel %s sends to %s only, and not to %s", c.Name, strings.Join(c.Domains, ", "), a)
		}
	}
	return nil
}

// AddRule adds a rule. It takes an administrator of the account, as a voyage
// does.
func (s *Store) AddRule(ctx context.Context, account string, by Actor, r Rule) (id int64, err error) {
	if err := s.mayPlan(ctx, account, by, "add rule", r.String()); err != nil {
		return 0, err
	}
	if err := s.checkRule(ctx, account, by, &r); err != nil {
		return 0, err
	}
	err = s.change(ctx, account, by, Administer, Account, "add rule", r.String(), func(tx pgx.Tx) error {
		// two at once wait here for each other, and are then counted
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('sidera serve rules ' || $1::text, 0))`, account); err != nil {
			return err
		}
		var have int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM rules WHERE account = $1 AND voyage_id IS NOT DISTINCT FROM $2 AND project_id IS NOT DISTINCT FROM $3`, account, r.Voyage, r.Project).Scan(&have); err != nil {
			return err
		}
		if have >= MaxRules {
			return fmt.Errorf("there are %d rules already, the most there can be", MaxRules)
		}
		return tx.QueryRow(ctx, `INSERT INTO rules (account, voyage_id, project_id, events, channel, addresses) VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`,
			account, r.Voyage, r.Project, r.Events, r.Channel, r.Addresses).Scan(&id)
	})
	return id, err
}

// ChangeRule replaces all of a rule but what it is for.
func (s *Store) ChangeRule(ctx context.Context, account string, by Actor, r Rule) error {
	if err := s.mayPlan(ctx, account, by, "change rule", fmt.Sprint(r.ID)); err != nil {
		return err
	}
	old, err := s.RuleOf(ctx, account, by, r.ID)
	if err != nil {
		return err
	}
	r.Voyage, r.Project = old.Voyage, old.Project
	if err := s.checkRule(ctx, account, by, &r); err != nil {
		return err
	}
	return s.change(ctx, account, by, Administer, Account, "change rule", r.String(), func(tx pgx.Tx) error {
		return one(tx.Exec(ctx, `UPDATE rules SET events = $3, channel = $4, addresses = $5 WHERE account = $1 AND id = $2`, account, r.ID, r.Events, r.Channel, r.Addresses))
	})
}

// RemoveRule removes a rule. What it led to is still sent.
func (s *Store) RemoveRule(ctx context.Context, account string, by Actor, id int64) error {
	if err := s.mayPlan(ctx, account, by, "remove rule", fmt.Sprint(id)); err != nil {
		return err
	}
	r, err := s.RuleOf(ctx, account, by, id)
	if err != nil {
		return err
	}
	return s.change(ctx, account, by, Administer, Account, "remove rule", r.String(), func(tx pgx.Tx) error {
		return one(tx.Exec(ctx, `DELETE FROM rules WHERE account = $1 AND id = $2`, account, id))
	})
}

// TestRule sends a message to each place of a rule that says it is a test.
func (s *Store) TestRule(ctx context.Context, account string, by Actor, id int64) error {
	if err := s.mayPlan(ctx, account, by, "test rule", fmt.Sprint(id)); err != nil {
		return err
	}
	r, err := s.RuleOf(ctx, account, by, id)
	if err != nil {
		return err
	}
	return s.change(ctx, account, by, Administer, Account, "test rule", r.String(), func(tx pgx.Tx) error {
		places := r.Addresses
		if len(places) == 0 {
			places = []string{""}
		}
		for _, a := range places {
			if err := (&about{}).add(ctx, tx, account, EventTest, r.Channel, a, []int64{id}, 0); err != nil {
				return err
			}
		}
		return nil
	})
}

// Unsent is a notice that was given up.
type Unsent struct {
	At               time.Time
	Event            string
	Channel, Address string
	Voyage, Project  string
	Run              int64 // 0: about none
	Error            string
}

// Unsent are the notices that were given up in the last day, the newest 100,
// for an administrator.
func (s *Store) Unsent(ctx context.Context, account string, by Actor) ([]Unsent, error) {
	if err := s.Allowed(ctx, account, by, Administer, Account); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT at, event, channel, address, voyage, project, coalesce(run, 0), error FROM notices
		WHERE account = $1 AND state = 'given up' AND at > now() - interval '1 day' - $2::interval ORDER BY id DESC LIMIT 100`, account, giveUp)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Unsent])
}

// about is what a notice is about.
type about struct {
	voyage, project         int64
	voyageName, projectName string
	schedule, zone          string
	run                     *int64
	state                   string
}

// add adds a notice for one place.
func (a *about) add(ctx context.Context, tx pgx.Tx, account, event, channel, address string, rules []int64, held int) error {
	_, err := tx.Exec(ctx, `INSERT INTO notices (account, event, channel, address, rules, voyage_id, voyage, project_id, project, schedule, zone, run, run_state, held)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)`,
		account, event, channel, address, rules, a.voyage, a.voyageName, a.project, a.projectName, a.schedule, a.zone, a.run, a.state, held)
	return err
}

// tell makes the notices of what happened, one for each place that a rule leads
// to, in the transaction in which it happens: so a notice is neither lost nor
// sent for nothing. events are what it may be told as, the best first: a place
// hears one of them. An event is told once an hour to a place, but for those
// that wait for a person.
func (a *about) tell(ctx context.Context, tx pgx.Tx, account string, events ...string) error {
	rows, err := tx.Query(ctx, `SELECT r.id, r.events, r.channel, CASE WHEN r.addresses = '{}' THEN ARRAY[''] ELSE r.addresses END FROM rules r
		WHERE r.account = $1 AND (r.voyage_id = $2 OR r.project_id = $3 OR r.voyage_id IS NULL AND r.project_id IS NULL) AND r.events && $4 ORDER BY r.id`, account, a.voyage, a.project, events)
	if err != nil {
		return err
	}
	type rule struct {
		ID        int64
		Events    []string
		Channel   string
		Addresses []string
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[rule])
	if err != nil {
		return err
	}
	type place struct{ channel, address string }
	type message struct {
		event int // of events
		rules []int64
	}
	to := map[place]*message{}
	for _, r := range found {
		best := slices.IndexFunc(events, func(e string) bool { return slices.Contains(r.Events, e) })
		for _, address := range r.Addresses {
			p := place{r.Channel, strings.ToLower(address)}
			m := to[p]
			if m == nil {
				m = &message{event: best}
				to[p] = m
			}
			m.event = min(m.event, best)
			m.rules = append(m.rules, r.ID)
		}
	}
	places := make([]place, 0, len(to))
	for p := range to {
		places = append(places, p)
	}
	// in one order, or two transactions could wait for each other
	slices.SortFunc(places, func(x, y place) int {
		return cmp.Or(cmp.Compare(events[to[x].event], events[to[y].event]), cmp.Compare(x.channel, y.channel), cmp.Compare(x.address, y.address))
	})
	project := a.project
	if a.voyage != 0 {
		project = 0 // a voyage may move to another
	}
	for _, p := range places {
		m := to[p]
		event := events[m.event]
		send, held := true, 0
		if event != EventWaiting && event != EventStopped {
			if err := tx.QueryRow(ctx, `INSERT INTO told AS t (account, voyage_id, project_id, event, channel, address) VALUES ($1, $2, $3, $4, $5, $6)
				ON CONFLICT (account, voyage_id, project_id, event, channel, address) DO UPDATE SET
					at = CASE WHEN t.at <= now() - interval '1 hour' THEN now() ELSE t.at END,
					held_until_then = CASE WHEN t.at <= now() - interval '1 hour' THEN t.held ELSE t.held_until_then END,
					held = CASE WHEN t.at <= now() - interval '1 hour' THEN 0 ELSE t.held + 1 END
				RETURNING held = 0, held_until_then`, account, a.voyage, project, event, p.channel, p.address).Scan(&send, &held); err != nil {
				return err
			}
		}
		if !send {
			continue
		}
		if err := a.add(ctx, tx, account, event, p.channel, p.address, m.rules, held); err != nil {
			return err
		}
	}
	return nil
}

// tellOfRun tells how a run ended or stopped, by what its row says now. A run
// that a person cancelled tells nobody.
func tellOfRun(ctx context.Context, tx pgx.Tx, account string, run int64) error {
	a := about{run: &run}
	var (
		mode      string
		cancelled bool
		changed   int
	)
	if err := tx.QueryRow(ctx, `SELECT coalesce(r.voyage_id, 0), r.voyage, coalesce(p.id, 0), coalesce(p.name, ''), r.schedule, coalesce(c.zone, ''), r.state, r.mode, r.cancel, r.changed
		FROM runs r LEFT JOIN projects p ON p.account = r.account AND p.id = (r.as_asked->>'Project')::bigint LEFT JOIN schedules c ON c.account = r.account AND c.id = r.schedule_id
		WHERE r.account = $1 AND r.id = $2`, account, run).Scan(&a.voyage, &a.voyageName, &a.project, &a.projectName, &a.schedule, &a.zone, &a.state, &mode, &cancelled, &changed); err != nil {
		return err
	}
	if cancelled {
		return nil
	}
	switch a.state {
	case Failed, Refused, Aborted:
		return a.tell(ctx, tx, account, EventFailed)
	case Interrupted:
		return a.tell(ctx, tx, account, EventStopped)
	case Waiting:
		return a.tell(ctx, tx, account, EventWaiting)
	case Succeeded:
		if mode == Simulate {
			if changed > 0 {
				return a.tell(ctx, tx, account, EventDrift, EventSucceeded)
			}
			return a.tell(ctx, tx, account, EventSucceeded)
		}
		var before string // of those that ran: one that somebody cancelled says nothing
		err := tx.QueryRow(ctx, `SELECT state FROM runs WHERE account = $1 AND voyage_id = $2 AND mode = 'apply' AND id < $3 AND NOT cancel
			AND state IN ('succeeded', 'failed', 'aborted', 'refused') ORDER BY id DESC LIMIT 1`, account, a.voyage, run).Scan(&before)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err == nil && before != Succeeded {
			return a.tell(ctx, tx, account, EventRecovered, EventSucceeded)
		}
		return a.tell(ctx, tx, account, EventSucceeded)
	}
	return nil // it goes on
}

// tellLeftOut tells that a time of a schedule started nothing.
func (c *Schedule) tellLeftOut(ctx context.Context, tx pgx.Tx, account string) error {
	a := about{voyage: c.Voyage, voyageName: c.VoyageName, schedule: c.Name, zone: c.Zone}
	if err := tx.QueryRow(ctx, `SELECT p.id, p.name FROM voyages v JOIN projects p ON p.account = v.account AND p.id = v.project_id WHERE v.account = $1 AND v.id = $2`, account, c.Voyage).Scan(&a.project, &a.projectName); err != nil {
		return err
	}
	return a.tell(ctx, tx, account, EventLeftOut)
}

// Remind tells a second time of the runs that wait for an answer, when a quarter
// of the time is left. It returns how many there are.
func (w *Worker) Remind(ctx context.Context, account string) (n int, err error) {
	err = pgx.BeginFunc(ctx, w.s.pool, func(tx pgx.Tx) error {
		ids, err := changedRuns(tx.Query(ctx, `UPDATE runs SET reminded = true WHERE account = $1 AND state = 'waiting' AND NOT reminded
			AND (question->>'until')::timestamptz - now() <= ((question->>'until')::timestamptz - (question->>'asked')::timestamptz) / 4 RETURNING id`, account))
		if err != nil {
			return err
		}
		n = len(ids)
		return tellOfRuns(ctx, tx, account, ids)
	})
	return n, err
}

// changedRuns are the runs that a statement changed.
func changedRuns(rows pgx.Rows, err error) ([]int64, error) {
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

// tellOfRuns is tellOfRun for each.
func tellOfRuns(ctx context.Context, tx pgx.Tx, account string, runs []int64) error {
	slices.Sort(runs)
	for _, id := range runs {
		if err := tellOfRun(ctx, tx, account, id); err != nil {
			return err
		}
	}
	return nil
}

// Offer tells the pages which channels the worker has. It has to say so again
// every minute: one that no worker has is not offered.
func (w *Worker) Offer(ctx context.Context, account string, channels []Channel) error {
	return pgx.BeginFunc(ctx, w.s.pool, func(tx pgx.Tx) error {
		for _, c := range slices.SortedFunc(slices.Values(channels), func(x, y Channel) int { return cmp.Compare(x.Name, y.Name) }) {
			domains := c.Domains
			if domains == nil {
				domains = []string{}
			}
			if _, err := tx.Exec(ctx, `INSERT INTO channels (account, name, kind, domains) VALUES ($1, $2, $3, $4)
				ON CONFLICT (account, name) DO UPDATE SET kind = excluded.kind, domains = excluded.domains, seen_at = now()`, account, c.Name, c.Kind, domains); err != nil {
				return err
			}
		}
		return nil
	})
}

// Notice is a message to send, with what it may say.
type Notice struct {
	ID               int64
	Key              string // its ID for whoever gets it: the same at each try
	At               time.Time
	Event            string
	Channel, Address string
	VoyageID         int64 // 0: about none
	Voyage           string
	ProjectID        int64
	Project          string
	Schedule, Zone   string
	Held             int
	Tries            int
	Run              int64 // 0: about none
	State            string
	Mode, AskedBy    string
	Started, Ended   *time.Time
	Until            *time.Time // when the time for an answer is over
}

// NextNotice gives the worker a notice that is due for one of the channels, or
// nil. If it does not say within a minute what became of it, another worker gets
// it: so a notice may be sent twice, but is not lost.
func (w *Worker) NextNotice(ctx context.Context, account string, channels []string) (*Notice, error) {
	rows, err := w.s.pool.Query(ctx, `WITH mine AS (UPDATE notices SET tries = tries + 1, next_at = now() + $3::interval
			WHERE account = $1 AND id = (SELECT d.id FROM notices d WHERE d.account = $1 AND d.state = 'due' AND d.next_at <= now() AND d.channel = ANY($2) ORDER BY d.next_at, d.id LIMIT 1 FOR UPDATE SKIP LOCKED)
			RETURNING *)
		SELECT n.id, n.key::text, n.at, n.event, n.channel, n.address, n.voyage_id, n.voyage, n.project_id, n.project, n.schedule, n.zone, n.held, n.tries,
			coalesce(n.run, 0), n.run_state, coalesce(r.mode, ''), coalesce(r.asked_name, ''), r.started_at, r.ended_at, CASE n.event WHEN 'waiting' THEN (r.question->>'until')::timestamptz END
		FROM mine n LEFT JOIN runs r ON r.account = n.account AND r.id = n.run WHERE n.account = $1`, account, channels, lease)
	if err != nil {
		return nil, err
	}
	n, err := pgx.CollectExactlyOneRow(rows, pgx.RowToAddrOfStructByPos[Notice])
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return n, err
}

// again is how long after a try that failed the next one is.
func again(tries int) time.Duration {
	waits := []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour}
	return waits[min(max(tries, 1), len(waits))-1]
}

// Sent records what became of a notice: why is "" if it was sent, and else says
// why not, in words for the pages. After a day it is given up. If another worker
// has it by now, that one says.
func (w *Worker) Sent(ctx context.Context, account string, n *Notice, why string) (over bool, err error) {
	err = w.s.pool.QueryRow(ctx, `UPDATE notices SET error = $4, sent_at = CASE $4 WHEN '' THEN now() END, next_at = now() + $5::interval,
			state = CASE WHEN $4 = '' THEN 'sent' WHEN at + $6::interval < now() + $5::interval THEN 'given up' ELSE 'due' END
		WHERE account = $1 AND id = $2 AND tries = $3 AND state = 'due' RETURNING state <> 'due'`, account, n.ID, n.Tries, why, again(n.Tries), giveUp).Scan(&over)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	return over, err
}

// Tidy gives up the notices that no worker could take for a day, as none has
// their channel, and deletes the old ones.
func (w *Worker) Tidy(ctx context.Context, account string) error {
	return pgx.BeginFunc(ctx, w.s.pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE notices SET state = 'given up', error = CASE tries WHEN 0 THEN 'no worker has the channel' ELSE error END
			WHERE account = $1 AND state = 'due' AND next_at < now() AND at < now() - $2::interval`, account, giveUp)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `DELETE FROM notices WHERE account = $1 AND at < now() - $2::interval`, account, noticesFor); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM told WHERE account = $1 AND at < now() - $2::interval`, account, noticesFor)
		return err
	})
}

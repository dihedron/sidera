package store

import (
	"errors"
	"fmt"
	"strings"
	"time"
	_ "time/tzdata" // the machine may have no time zones

	"github.com/robfig/cron/v3"
)

// What the text of a schedule may be.
const (
	maxSpec = 100
	maxZone = 64
)

// Times are the times of a schedule: a cron expression of five fields in a time
// zone.
type Times struct {
	cron *cron.SpecSchedule
	zone *time.Location
	// hourly: the expression names no hour, so it goes on through both hours
	// when a clock is set back.
	hourly bool
}

// ParseTimes reads an expression and the name of a time zone, such as
// Europe/Rome. It refuses an expression that never comes, such as 0 0 30 2 *.
func ParseTimes(spec, zone string) (*Times, error) {
	fields := strings.Fields(spec)
	// "=" would name another zone, and "@" be a word such as @daily
	if len(spec) > maxSpec || len(fields) != 5 || strings.ContainsAny(spec, "=@") {
		return nil, fmt.Errorf("the times %.*q: want the five fields of cron, minute, hour, day, month and day of the week, such as 30 2 * * *", maxSpec, spec)
	}
	s, err := cron.ParseStandard(spec)
	if err != nil {
		return nil, fmt.Errorf("the times %q: %w", spec, err)
	}
	// "Local" is the zone of whichever machine reads it
	if zone == "" || zone == "Local" || len(zone) > maxZone {
		return nil, errors.New("the time zone: want its name, such as Europe/Rome or UTC")
	}
	z, err := time.LoadLocation(zone)
	if err != nil {
		return nil, fmt.Errorf("the time zone %q is not known: want a name such as Europe/Rome or UTC", zone)
	}
	t := &Times{cron: s.(*cron.SpecSchedule), zone: z, hourly: fields[1] == "*"}
	if t.Next(time.Now()).IsZero() {
		return nil, fmt.Errorf("the times %q never come", spec)
	}
	return t, nil
}

// Next is the first time after another; zero if there is none within five
// years. A time that does not exist, as the clock is set forward over it, is
// when the clock has jumped. One that comes twice, as the clock is set back, is
// the first of the two.
func (t *Times) Next(after time.Time) time.Time {
	after = after.In(t.zone)
	if t.hourly {
		return t.cron.Next(after)
	}
	// cron alone passes over a time that does not exist, and gives both of one
	// that comes twice. So it counts on a clock that is never set.
	clock := time.Date(after.Year(), after.Month(), after.Day(), after.Hour(), after.Minute(), after.Second(), 0, time.UTC)
	for {
		if clock = t.cron.Next(clock); clock.IsZero() {
			return clock
		}
		if at := t.at(clock); at.After(after) {
			return at
		}
	}
}

// at is when the clocks of the zone first show what clock does, or pass it.
func (t *Times) at(clock time.Time) time.Time {
	shown := func(at time.Time) time.Time {
		_, offset := at.Zone()
		return at.Add(time.Duration(offset) * time.Second)
	}
	at := time.Date(clock.Year(), clock.Month(), clock.Day(), clock.Hour(), clock.Minute(), 0, 0, t.zone)
	start, end := at.ZoneBounds()
	switch d := shown(at).Sub(clock); {
	case d > 0: // it does not exist, and at is after the jump
		return start
	case d < 0:
		return end
	}
	if start.IsZero() {
		return at
	}
	_, before := start.Add(-time.Second).Zone()
	if first := clock.Add(-time.Duration(before) * time.Second).In(t.zone); first.Before(start) {
		return first
	}
	return at
}

// Following are the first n times after another, or fewer if there are no more.
func (t *Times) Following(after time.Time, n int) (all []time.Time) {
	for range n {
		if after = t.Next(after); after.IsZero() {
			break
		}
		all = append(all, after)
	}
	return all
}

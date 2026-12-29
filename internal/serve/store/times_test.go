package store

import (
	"slices"
	"testing"
	"time"
)

func TestTimes(t *testing.T) {
	for _, x := range []struct {
		name, spec, zone, after string
		want                    []string
	}{
		{"each night", "30 2 * * *", "UTC", "2027-03-27T02:30:00Z", []string{"2027-03-28T02:30:00Z", "2027-03-29T02:30:00Z"}},
		{"no change of the clock", "30 2 * * *", "Asia/Kolkata", "2027-03-27T00:00:00Z", []string{"2027-03-27T21:00:00Z", "2027-03-28T21:00:00Z"}},
		{"Mondays", "0 8 * * MON", "Europe/Rome", "2026-12-29T00:00:00Z", []string{"2027-01-04T07:00:00Z", "2027-01-11T07:00:00Z"}},
		// summer time begins on 2027-03-28 at 02:00, which is 01:00 UTC
		{"it does not exist", "30 2 * * *", "Europe/Rome", "2027-03-27T00:00:00Z", []string{"2027-03-27T01:30:00Z", "2027-03-28T01:00:00Z", "2027-03-29T00:30:00Z"}},
		{"two that do not exist are one", "0,30 2 * * *", "Europe/Rome", "2027-03-28T00:00:00Z", []string{"2027-03-28T01:00:00Z", "2027-03-29T00:00:00Z"}},
		{"nor beside the next", "0 2,3 * * *", "Europe/Rome", "2027-03-28T00:00:00Z", []string{"2027-03-28T01:00:00Z", "2027-03-29T00:00:00Z"}},
		{"on through the jump", "*/30 * * * *", "Europe/Rome", "2027-03-28T00:15:00Z", []string{"2027-03-28T00:30:00Z", "2027-03-28T01:00:00Z", "2027-03-28T01:30:00Z"}},
		// it ends on 2027-10-31 at 03:00, which is 01:00 UTC
		{"it comes twice", "30 2 * * *", "Europe/Rome", "2027-10-30T12:00:00Z", []string{"2027-10-31T00:30:00Z", "2027-11-01T01:30:00Z"}},
		{"asked between the two", "45 2 * * *", "Europe/Rome", "2027-10-31T01:10:00Z", []string{"2027-11-01T01:45:00Z"}},
		{"after both", "0 3 * * *", "Europe/Rome", "2027-10-31T00:30:00Z", []string{"2027-10-31T02:00:00Z"}},
		{"on through both", "30 * * * *", "Europe/Rome", "2027-10-31T00:00:00Z", []string{"2027-10-31T00:30:00Z", "2027-10-31T01:30:00Z", "2027-10-31T02:30:00Z"}},
		// the clock is set by half an hour
		{"half an hour", "15 2 * * *", "Australia/Lord_Howe", "2027-10-02T00:00:00Z", []string{"2027-10-02T15:30:00Z", "2027-10-03T15:15:00Z"}},
		{"midnight does not exist", "0 0 * * *", "Africa/Cairo", "2027-04-29T00:00:00Z", []string{"2027-04-29T22:00:00Z", "2027-04-30T21:00:00Z"}},
	} {
		after, err := time.Parse(time.RFC3339, x.after)
		if err != nil {
			t.Fatal(err)
		}
		times, err := ParseTimes(x.spec, x.zone)
		if err != nil {
			t.Errorf("%s: %v", x.name, err)
			continue
		}
		var got []string
		for _, at := range times.Following(after, len(x.want)) {
			got = append(got, at.UTC().Format(time.RFC3339))
		}
		if !slices.Equal(got, x.want) {
			t.Errorf("%s: got %q, want %q", x.name, got, x.want)
		}
	}
}

func TestTimesRefused(t *testing.T) {
	for _, x := range [][2]string{
		{"", "UTC"}, {"* * * *", "UTC"}, {"0 * * * * *", "UTC"}, {"@daily", "UTC"}, {"@every 1s", "UTC"}, {"60 * * * *", "UTC"}, {"0 0 30 2 *", "UTC"},
		{"TZ=UTC", "UTC"}, {"CRON_TZ=UTC 0 0 * * *", "UTC"}, {"TZ=UTC 0 0 * *", "UTC"},
		{"0 0 * * *", ""}, {"0 0 * * *", "Local"}, {"0 0 * * *", "Europe/Atlantis"}, {"0 0 * * *", "../../etc/passwd"},
	} {
		if _, err := ParseTimes(x[0], x[1]); err == nil {
			t.Errorf("%q is taken", x)
		}
	}
}

// FuzzTimes: no text makes it panic or take long, and the times only go on, on
// whole minutes.
func FuzzTimes(f *testing.F) {
	for _, spec := range []string{"30 2 * * *", "*/15 * * * *", "0 0 29 2 *", "0-10/3,5 1,2 1-7 JAN-MAR mon", "TZ=", "@daily", "? ? ? ? ?", "0 0 31 */2 7"} {
		for _, zone := range []string{"Europe/Rome", "Australia/Lord_Howe", "UTC", "../x"} {
			f.Add(spec, zone, int64(1_806_192_000))
		}
	}
	f.Fuzz(func(t *testing.T, spec, zone string, after int64) {
		times, err := ParseTimes(spec, zone)
		if err != nil {
			return
		}
		last := time.Unix(after%4_000_000_000, 0)
		for _, at := range times.Following(last, 5) {
			if !at.After(last) || at.Second() != 0 {
				t.Fatalf("%q in %q: %s after %s", spec, zone, at, last)
			}
			last = at
		}
	})
}

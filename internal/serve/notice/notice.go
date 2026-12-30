// Package notice tells people what happens in "sidera serve"
// (.specs/sidera-serve-notices.md): it writes the messages, and sends them by
// e-mail, to chat systems, to webhooks and through plugins. The store says what
// there is to tell, and to whom.
package notice

import (
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/dihedron/sidera/internal/serve/store"
	"github.com/dihedron/sidera/pkg/sdk"
)

// maxName is how much of a name a message shows, in characters.
const maxName = 100

// name makes a text of somebody else's fit into one line of a message: without
// characters that end the line, that do something in a terminal, or that turn
// the text around them.
func name(text string) string {
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029' || r == utf8.RuneError {
			return ' '
		}
		return r
	}, text)
	text = strings.Join(strings.Fields(text), " ")
	if utf8.RuneCountInString(text) > maxName {
		text = string([]rune(text)[:maxName-3]) + "..."
	}
	return text
}

// says are the subject and the first sentence of each event, of the voyage or
// the project that is named.
var says = map[string][2]string{
	store.EventFailed:    {"%s failed", "The voyage %s failed."},
	store.EventStopped:   {"%s was interrupted", "The voyage %s was interrupted. Somebody has to resume it or give it up."},
	store.EventWaiting:   {"%s waits for an answer", "The voyage %s waits for the answer of a person."},
	store.EventRecovered: {"%s works again", "The voyage %s succeeded, after the application before it did not."},
	store.EventLeftOut:   {"%s did not run", "A time of a schedule of the voyage %s passed without a run."},
	store.EventCommit:    {"%s has a new commit", "A new commit of the project %s waits for approval."},
	store.EventDrift:     {"%s would change something", "A simulation of the voyage %s found something to change."},
	store.EventSucceeded: {"%s succeeded", "The voyage %s succeeded."},
	store.EventTest:      {"a test%s", "This is a test of a rule for notices. Nothing happened%s."},
}

// Compose writes the message of a notice, with links that start with base. It
// has names, times and a link, and nothing else that a run knows: no error, no
// question, no parameter and no host.
func Compose(n *store.Notice, base string) sdk.Notice {
	out := sdk.Notice{
		ID: n.Key, Event: n.Event, At: n.At, Held: n.Held, To: n.Address, Schedule: name(n.Schedule),
		Voyage: sdk.NoticeOf{ID: n.VoyageID, Name: name(n.Voyage)}, Project: sdk.NoticeOf{ID: n.ProjectID, Name: name(n.Project)},
	}
	what := out.Voyage.Name
	switch {
	case n.Event == store.EventTest:
		what, out.URL = "", base+"/notices"
	case n.Event == store.EventCommit:
		what, out.URL = out.Project.Name, fmt.Sprintf("%s/projects/%d", base, n.ProjectID)
	case n.Run != 0:
		out.URL = fmt.Sprintf("%s/runs/%d", base, n.Run)
	default:
		out.URL = fmt.Sprintf("%s/voyages/%d", base, n.VoyageID)
	}
	zone := time.UTC
	if z, err := time.LoadLocation(n.Zone); err == nil && n.Zone != "" {
		zone = z
	}
	var facts strings.Builder
	fact := func(label, value string) {
		if value != "" {
			fmt.Fprintf(&facts, "%-10s %s\n", label, value)
		}
	}
	when := func(label string, t *time.Time) {
		if t != nil {
			fact(label, t.In(zone).Format("2006-01-02 15:04 MST"))
		}
	}
	if n.Run != 0 {
		out.Run = &sdk.NoticeRun{ID: n.Run, Mode: n.Mode, State: n.State, AskedBy: name(n.AskedBy)}
		fact("Run", fmt.Sprintf("%d, %s", n.Run, n.Mode))
		if n.Schedule != "" {
			fact("Asked by", fmt.Sprintf("schedule %s (program %s)", out.Schedule, out.Run.AskedBy))
		} else {
			fact("Asked by", out.Run.AskedBy)
		}
		if n.Started != nil {
			out.Run.Started = *n.Started
		}
		if n.Ended != nil {
			out.Run.Ended = *n.Ended
		}
		when("Started", n.Started)
		when("Ended", n.Ended)
		when("Answer by", n.Until)
	} else {
		fact("Schedule", out.Schedule)
		when("Time", &n.At)
	}
	if n.Held > 0 {
		times := "times"
		if n.Held == 1 {
			times = "time"
		}
		fact("Not told", fmt.Sprintf("it happened %d %s more since the last message", n.Held, times))
	}
	s := says[n.Event]
	out.Subject = "[sidera] " + fmt.Sprintf(s[0], what)
	out.Text = fmt.Sprintf(s[1], what) + "\n\n" + facts.String() + "\n" + out.URL + "\n"
	return out
}

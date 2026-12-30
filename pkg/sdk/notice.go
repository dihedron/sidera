package sdk

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

// Channel is a kind of channel for the notices of "sidera serve", such as a
// chat system (.specs/sidera-serve-notices.md): a ChannelOf.
type Channel interface {
	channel() (*pluginv1.Channel, sender, error)
}

// sender sends a notice through a channel that has the settings.
type sender func(ctx context.Context, settings *pluginv1.Map, secrets map[string][]byte, n Notice) error

// ChannelOf is a kind of channel whose settings are In, a struct as for the
// input of an operation. What is secret in them, such as the address that a chat
// system gives, has the type Secret.
type ChannelOf[In any] struct {
	Kind string // lower-case letters, digits and -, from a letter, at most 32
	Doc  string
	// Send sends one notice, once, before the deadline of ctx: the server has
	// it done again if it fails, and so the same notice may come twice. Its
	// error is an Errorf with the kind unavailable, permission, not_found or
	// invalid_argument, and never holds a secret.
	Send func(ctx context.Context, settings In, n Notice) error
}

// Notice says that something happened in "sidera serve". The names in it are
// as people wrote them: Send escapes what has a meaning where they go.
type Notice struct {
	ID    string    // the same when it is sent again
	Event string    // failed, stopped, waiting, recovered, left out, commit, drift, succeeded or test
	At    time.Time // when it happened
	Held  int       // how many like it were not sent since the last one
	// Subject and Text are ready to use. Text has all of it, with the address
	// of the page.
	Subject, Text string
	URL           string // the page
	To            string // the address, for e-mail, which is built in; else empty
	Voyage        NoticeOf
	Project       NoticeOf
	Schedule      string     // "" if none has a part in it
	Run           *NoticeRun // nil if there is none
}

// NoticeOf is what a notice is about; the zero value is nothing.
type NoticeOf struct {
	ID   int64
	Name string
}

// NoticeRun is the run that a notice is about.
type NoticeRun struct {
	ID             int64
	Mode           string // apply or simulate
	State          string
	AskedBy        string
	Started, Ended time.Time // zero: not yet
}

var channelKind = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// channel is what the manifest says of the kind, and what sends for it.
func (c ChannelOf[In]) channel() (*pluginv1.Channel, sender, error) {
	if !channelKind.MatchString(c.Kind) {
		return nil, nil, fmt.Errorf("invalid kind %q: want %s", c.Kind, channelKind)
	}
	if c.Send == nil {
		return nil, nil, fmt.Errorf("%s: no Send", c.Kind)
	}
	s, err := schemaOf[In](false)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", c.Kind, err)
	}
	return &pluginv1.Channel{Kind: c.Kind, Doc: c.Doc, Settings: s}, func(ctx context.Context, m *pluginv1.Map, secrets map[string][]byte, n Notice) error {
		in, err := decode[In](m, secrets)
		if err != nil {
			return &Error{Kind: "invalid_argument", Message: err.Error()}
		}
		return c.Send(ctx, in, n)
	}, nil
}

// Send serves Notifier.Send.
func (pr *provider) Send(ctx context.Context, r *pluginv1.SendRequest) (_ *pluginv1.SendResponse, err error) {
	defer guard(&err)
	send, ok := pr.channels[r.GetKind()]
	if !ok {
		return nil, status.Errorf(codes.NotFound, "no channel of the kind %q", r.GetKind())
	}
	n, err := noticeFrom(r.GetNotice())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if err := send(ctx, r.GetSettings(), r.GetSecrets(), n); err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return nil, late(err)
		}
		return &pluginv1.SendResponse{Error: wire(err)}, nil
	}
	return &pluginv1.SendResponse{}, nil
}

// noticeFrom reads a notice from its message.
func noticeFrom(m *pluginv1.Notice) (Notice, error) {
	var errs []error
	at := func(text string) time.Time {
		if text == "" {
			return time.Time{}
		}
		t, err := time.Parse(time.RFC3339Nano, text)
		errs = append(errs, err)
		return t
	}
	n := Notice{
		ID: m.GetId(), Event: m.GetEvent(), At: at(m.GetAt()), Held: int(m.GetHeld()), Subject: m.GetSubject(), Text: m.GetText(), URL: m.GetUrl(), To: m.GetTo(),
		Voyage: NoticeOf{m.GetVoyage().GetId(), m.GetVoyage().GetName()}, Project: NoticeOf{m.GetProject().GetId(), m.GetProject().GetName()}, Schedule: m.GetSchedule(),
	}
	if r := m.GetRun(); r != nil {
		n.Run = &NoticeRun{ID: r.GetId(), Mode: r.GetMode(), State: r.GetState(), AskedBy: r.GetAskedBy(), Started: at(r.GetStarted()), Ended: at(r.GetEnded())}
	}
	return n, errors.Join(errs...)
}

// Message is the notice as the protocol has it. The engine makes it; plugins
// do not need it.
func (n Notice) Message() *pluginv1.Notice {
	text := func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return t.UTC().Format(time.RFC3339Nano)
	}
	of := func(o NoticeOf) *pluginv1.NoticeOf {
		if o == (NoticeOf{}) {
			return nil
		}
		return &pluginv1.NoticeOf{Id: o.ID, Name: o.Name}
	}
	m := &pluginv1.Notice{
		Id: n.ID, Event: n.Event, At: text(n.At), Held: int32(min(n.Held, 1<<30)), Subject: n.Subject, Text: n.Text, Url: n.URL, To: n.To, //nolint:gosec // bounded
		Voyage: of(n.Voyage), Project: of(n.Project), Schedule: n.Schedule,
	}
	if r := n.Run; r != nil {
		m.Run = &pluginv1.NoticeRun{Id: r.ID, Mode: r.Mode, State: r.State, AskedBy: r.AskedBy, Started: text(r.Started), Ended: text(r.Ended)}
	}
	return m
}

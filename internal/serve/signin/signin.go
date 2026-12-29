// Package signin asks the providers of an organisation who somebody is, and in
// which groups (.specs/sidera-sign-in.md). What they may do is no question for
// them: the store knows.
package signin

import (
	"context"
	"errors"
	"net/url"
	"regexp"

	"github.com/dihedron/sidera/internal/serve/store"
)

// ErrDenied is the answer of a provider that works, and does not let the
// person in. Any other error says that it does not work.
var ErrDenied = errors.New("the provider does not let this person in")

// Provider knows people and their groups. It is a Password or a Browser too.
type Provider interface {
	// Name is in the identity of the users, and never changes.
	Name() string
	// Title is for people, on the page where they sign in.
	Title() string
	// Allow are the groups whose members may use sidera.
	Allow() []string
	// Again asks whether the person of a session is still welcome, and in
	// which groups, with the state that the sign-in or the last call gave.
	// ErrDenied ends their sessions; any other error leaves them as they are,
	// for a limited time.
	Again(ctx context.Context, state []byte) (store.Identity, []byte, error)
}

// Password is a provider for which people type a name and a password here.
type Password interface {
	Provider
	SignIn(ctx context.Context, name, password string) (id store.Identity, state []byte, err error)
}

// Browser is a provider that people sign in at, and come back from. callback
// is the address that it sends them back to.
type Browser interface {
	Provider
	// Begin gives the address to send the browser to, and what a cookie has
	// to keep until it comes back.
	Begin(ctx context.Context, callback string) (to, cookie string, err error)
	// Finish reads what the browser came back with. session is what the
	// provider calls the session, for Ended; it may be "".
	Finish(ctx context.Context, callback, cookie string, back url.Values) (id store.Identity, state []byte, session string, err error)
	// Ended reads the message of the provider that a session, or if session
	// is "" all those of a subject, have ended there.
	Ended(ctx context.Context, message string) (subject, session string, err error)
}

var name = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N}._@ -]{0,127}$`)

// CheckName says whether a text can be the name that somebody signs in with.
// What cannot may be a password in the wrong field: it belongs in no log.
func CheckName(text string) bool { return name.MatchString(text) }

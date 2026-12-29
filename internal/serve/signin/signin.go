// Package signin asks the providers of an organisation who somebody is, and in
// which groups (.specs/sidera-sign-in.md). What they may do is no question for
// them: the store knows.
package signin

import (
	"context"
	"errors"
	"regexp"

	"github.com/dihedron/sidera/internal/serve/store"
)

// ErrDenied is the answer of a provider that works, and does not let the
// person in. Any other error says that it does not work.
var ErrDenied = errors.New("the provider does not let this person in")

// Provider says who signs in with a name and a password.
type Provider interface {
	// Name is in the identity of the users, and never changes.
	Name() string
	// Title is for people, on the page where they sign in.
	Title() string
	// Allow are the groups whose members may use sidera.
	Allow() []string
	// SignIn checks a password. state is what Again needs later.
	SignIn(ctx context.Context, name, password string) (id store.Identity, state []byte, err error)
	// Again asks whether the person of a session is still welcome, and in
	// which groups. ErrDenied ends their sessions; any other error leaves them
	// as they are, for a limited time.
	Again(ctx context.Context, state []byte) (store.Identity, []byte, error)
}

var name = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N}._@ -]{0,127}$`)

// CheckName says whether a text can be the name that somebody signs in with.
// What cannot may be a password in the wrong field: it belongs in no log.
func CheckName(text string) bool { return name.MatchString(text) }

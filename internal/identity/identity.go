// Package identity asks for tokens that say who runs sidera
// (.specs/sidera-identity.md §3). On the command line a SPIRE agent gives
// them, or another that has the Workload API of SPIFFE: it asks the kernel
// which process is calling, so nobody has to hold a key for it.
package identity

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/user"
	"strings"
	"time"

	"github.com/spiffe/go-spiffe/v2/spiffeid"
	"github.com/spiffe/go-spiffe/v2/svid/jwtsvid"
	"github.com/spiffe/go-spiffe/v2/workloadapi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Timeout is how long the agent has for an answer. It answers from memory, or
// asks its server once.
const Timeout = 15 * time.Second

// Source gives a token for an audience: the one service that may accept it.
type Source func(ctx context.Context, audience string) ([]byte, error)

// SPIFFE is where the identity of the process comes from.
type SPIFFE struct {
	Socket string // unix:///PATH of the agent; "" for none
	ID     string // the one to ask for, of several; "" if the process has one
	// Who is what the agent sees, for its refusals; "" for a user who runs
	// sidera on the command line.
	Who string
}

// Check refuses a socket that is not one of this machine, as the agent has to
// see the process that calls, and an ID that is not one of SPIFFE.
func (s SPIFFE) Check() error {
	if s.Socket == "" {
		if s.ID != "" {
			return errors.New("identity.id needs identity.spiffe")
		}
		return nil
	}
	// on Windows too, where a project of Linux is written and checked, though
	// no agent has such a socket there
	if !strings.HasPrefix(s.Socket, "unix:///") {
		return fmt.Errorf("identity.spiffe: %q: want the socket of an agent on this machine, such as unix:///run/spire/agent/public/api.sock", s.Socket)
	}
	if s.ID != "" {
		if _, err := spiffeid.FromString(s.ID); err != nil {
			return fmt.Errorf("identity.id: %q: want one such as spiffe://example.org/deploy: %w", s.ID, err)
		}
	}
	return nil
}

// Source is nil without a socket.
func (s SPIFFE) Source() Source {
	if s.Socket == "" {
		return nil
	}
	return s.token
}

// token asks the agent for a JWT-SVID. Which one of several counts is for the
// project to say: the first would depend on the order of the agent. The
// signature is not checked: whoever gets the token does that.
func (s SPIFFE) token(ctx context.Context, audience string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	if err := s.Check(); err != nil {
		return nil, err
	}
	params := jwtsvid.Params{Audience: audience}
	if s.ID != "" {
		id, err := spiffeid.FromString(s.ID)
		if err != nil {
			return nil, err
		}
		params.Subject = id
	}
	c, err := workloadapi.New(ctx, workloadapi.WithAddr(s.Socket))
	if err != nil {
		return nil, fmt.Errorf("the SPIFFE agent at %s: %w", s.Socket, err)
	}
	defer func() { _ = c.Close() }()
	svids, err := c.FetchJWTSVIDs(ctx, params)
	switch {
	case status.Code(err) == codes.PermissionDenied:
		return nil, fmt.Errorf("the SPIFFE agent at %s has no identity for %s: it needs an entry on this machine", s.Socket, s.who())
	case err != nil:
		return nil, fmt.Errorf("the SPIFFE agent at %s: %w", s.Socket, err)
	case len(svids) > 1:
		ids := make([]string, len(svids))
		for i, v := range svids {
			ids[i] = v.ID.String()
		}
		advice := "name one in identity.id"
		if s.Who != "" {
			advice = "let only one of its entries fit"
		}
		return nil, fmt.Errorf("the SPIFFE agent at %s has several identities for %s: %s: %s", s.Socket, s.who(), advice, strings.Join(ids, ", "))
	}
	return []byte(svids[0].Marshal()), nil
}

// who is the process as an agent sees it.
func (s SPIFFE) who() string {
	if s.Who != "" {
		return s.Who
	}
	who, program := fmt.Sprintf("user ID %d", os.Getuid()), "this program"
	if u, err := user.Current(); err == nil {
		who = "user " + u.Username
	}
	if p, err := os.Executable(); err == nil {
		program = p
	}
	return who + " and " + program
}

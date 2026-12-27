// Package state reads where the commands record runs: state.* of sidera.yaml
// and --state (.specs/sidera-durability.md §5).
package state

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"github.com/dihedron/sidera/internal/config"
	"github.com/dihedron/sidera/internal/durability/dbos"
	"github.com/dihedron/sidera/internal/secret"
)

// ErrNone is returned by the commands that need a database when there is none.
var ErrNone = errors.New("no database of runs: set state.url in sidera.yaml, or give --state")

// Option is --state, for the commands that take it.
type Option struct {
	State string `long:"state" value-name:"URL" description:"PostgreSQL database that records the run, so that it can be resumed; none for no database (default: state.url of sidera.yaml)"`
}

// Resolve is the database to use, with the password of its user, and the key
// if withKey is set. It is ErrNone if there is none.
func (o Option) Resolve(ctx context.Context, root string, cfg *config.Config, withKey bool) (dbos.Config, error) {
	s := cfg.State
	if o.State != "" {
		s.URL = o.State
	}
	if s.URL == "" || s.URL == "none" {
		return dbos.Config{}, ErrNone
	}
	out := dbos.Config{URL: s.URL, NoMigrate: !s.Migrate, Keep: s.Keep}
	read := func(name string, r *secret.Ref) (string, error) {
		v, err := secret.Resolver{Root: root}.Resolve(ctx, *r)
		if err != nil {
			return "", fmt.Errorf("%s: %w", name, err)
		}
		return strings.TrimRight(string(v), "\r\n"), nil
	}
	var err error
	if s.Password != nil {
		if out.Password, err = read("state.password", s.Password); err != nil {
			return out, err
		}
	}
	if !withKey {
		return out, nil
	}
	if s.Key == nil {
		return out, errors.New("state.key is not set: it seals what the database holds. Make one with: openssl rand -base64 32")
	}
	k, err := read("state.key", s.Key)
	if err != nil {
		return out, err
	}
	if out.Key, err = base64.StdEncoding.DecodeString(k); err != nil || len(out.Key) != dbos.KeySize {
		return out, fmt.Errorf("state.key: want %d bytes in base64, as openssl rand -base64 %d makes them", dbos.KeySize, dbos.KeySize)
	}
	return out, nil
}

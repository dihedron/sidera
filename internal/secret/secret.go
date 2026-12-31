// Package secret holds secret references (spec §4): a backend and a location,
// such as env:DB_PASSWORD, file:keys/db.pass, vault:kv/db#password or
// sops:secrets.yaml#db.password, or identity:openbao. A reference is not a secret: it can be
// printed, logged and stored; the value it names is resolved by the engine
// only when it is sent to a field typed secret, and registered with the
// redactor at that moment.
package secret

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// MaxSize caps a secret, whatever its backend.
const MaxSize = 64 << 10

// maxLocation caps the part of a reference after the backend.
const maxLocation = 1024

var (
	envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	// backendName is a backend: env and file are built in, as
	// identity is, and any other is served by a plugin (.specs/sidera-secret-sources.md).
	backendName = regexp.MustCompile(`^[a-z][a-z0-9]{0,15}$`)
)

// Identity is the backend whose secrets are tokens that say who runs sidera,
// for the audience that is their location (.specs/sidera-identity.md §3).
const Identity = "identity"

// Builtin tells whether the engine resolves backend itself.
func Builtin(backend string) bool { return Local(backend) || backend == Identity }

// Local tells whether backend needs nothing but this machine: neither a plugin
// nor somebody who vouches for the run.
func Local(backend string) bool { return backend == "env" || backend == "file" }

// CheckBackend checks the name of a backend a plugin serves.
func CheckBackend(name string) error {
	if !backendName.MatchString(name) {
		return fmt.Errorf("invalid secret backend %q: want %s", name, backendName)
	}
	if Builtin(name) {
		return fmt.Errorf("secret backend %q is built in", name)
	}
	return nil
}

// Ref is a secret reference.
type Ref struct {
	Backend  string
	Location string
}

// Parse reads "backend:location".
func Parse(s string) (Ref, error) {
	backend, location, ok := strings.Cut(s, ":")
	if !ok || location == "" {
		return Ref{}, fmt.Errorf("secret reference %q: want backend:location, such as env:NAME or file:path", s)
	}
	r := Ref{Backend: backend, Location: location}
	switch backend {
	case "env":
		if !envName.MatchString(location) {
			return Ref{}, fmt.Errorf("secret reference %q: invalid environment variable name", s)
		}
	case "file":
		if strings.ContainsRune(location, 0) {
			return Ref{}, fmt.Errorf("secret reference %q: invalid path", s)
		}
	case Identity:
		if len(location) > maxLocation || strings.ContainsFunc(location, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
			return Ref{}, errors.New("secret reference identity:...: invalid audience: want the name of a service, such as identity:openbao")
		}
	default:
		if !backendName.MatchString(backend) {
			return Ref{}, fmt.Errorf("secret reference: invalid backend %q: want %s", backend, backendName)
		}
		if len(location) > maxLocation {
			return Ref{}, fmt.Errorf("secret reference %s:...: location longer than %d bytes", backend, maxLocation)
		}
		if strings.ContainsAny(location, "\x00\n") {
			return Ref{}, fmt.Errorf("secret reference %s:...: invalid location", backend)
		}
	}
	return r, nil
}

// Prefixes are the references that a fleet plugin may give
// (.specs/sidera-conveniences.md §6), such as "vault:kv/hosts/".
type Prefixes []string

// ParsePrefix checks one of them.
func ParsePrefix(s string) error {
	backend, location, ok := strings.Cut(s, ":")
	if !ok || !Builtin(backend) && !backendName.MatchString(backend) {
		return fmt.Errorf("%q: want the start of a secret reference, such as vault:kv/hosts/", s)
	}
	if !plainPath(location) {
		return fmt.Errorf("%q: .., %% and \\ cannot be in it", s)
	}
	return nil
}

// Allow tells whether r is one of p or below it: a prefix ends where a name in
// the reference does, so that vault:kv/hosts does not allow
// vault:kv/hosts-admin. What a store could read as a way up is refused.
func (p Prefixes) Allow(r Ref) bool {
	s := r.String()
	return plainPath(r.Location) && slices.ContainsFunc(p, func(prefix string) bool {
		rest, ok := strings.CutPrefix(s, prefix)
		return ok && (rest == "" || strings.ContainsAny(prefix[len(prefix)-1:], ":/#._") || strings.ContainsAny(rest[:1], "/#"))
	})
}

func plainPath(location string) bool {
	return !strings.ContainsAny(location, `%\`) && !slices.Contains(strings.FieldsFunc(location, func(r rune) bool { return r == '/' || r == '#' }), "..")
}

func (r Ref) String() string { return r.Backend + ":" + r.Location }

// MarshalJSON writes the reference, never a value, as {"secret": "backend:location"},
// so that it cannot be taken for a plain string.
func (r Ref) MarshalJSON() ([]byte, error) {
	return json.Marshal(map[string]string{"secret": r.String()})
}

// Env reads environment variables; os.LookupEnv by default.
type Env func(name string) (string, bool)

// Resolver resolves references with the built-in backends. Paths of file
// references are relative to Root.
type Resolver struct {
	Root   string
	LookUp Env
	// Token gives the tokens of identity references; nil where nobody vouches
	// for the run.
	Token func(ctx context.Context, audience string) ([]byte, error)
}

// ErrPlugin says the backend is served by a plugin.
var ErrPlugin = errors.New("backend served by a plugin")

// Resolve returns the value r names. Values are never part of an error.
func (res Resolver) Resolve(ctx context.Context, r Ref) ([]byte, error) {
	switch r.Backend {
	case "env":
		look := res.LookUp
		if look == nil {
			look = os.LookupEnv
		}
		v, ok := look(r.Location)
		if !ok {
			return nil, fmt.Errorf("secret %s: environment variable not set", r)
		}
		return []byte(v), nil
	case "file":
		path := r.Location
		if !filepath.IsAbs(path) {
			path = filepath.Join(res.Root, path)
		}
		f, err := os.Open(filepath.Clean(path))
		if err != nil {
			return nil, fmt.Errorf("secret %s: %w", r, err)
		}
		defer func() { _ = f.Close() }()
		b, err := io.ReadAll(io.LimitReader(f, MaxSize+1))
		if err != nil {
			return nil, fmt.Errorf("secret %s: %w", r, err)
		}
		if len(b) > MaxSize {
			return nil, fmt.Errorf("secret %s: larger than %d bytes", r, MaxSize)
		}
		return bytes.TrimSuffix(b, []byte("\n")), nil
	case Identity:
		if res.Token == nil {
			return nil, fmt.Errorf("secret %s: nobody here says who runs sidera: set identity.spiffe in sidera.yaml", r)
		}
		v, err := res.Token(ctx, r.Location)
		if err != nil {
			return nil, fmt.Errorf("secret %s: %w", r, err)
		}
		return v, nil
	default:
		return nil, fmt.Errorf("secret %s: %w", r, ErrPlugin)
	}
}

// Source resolves a reference to a backend served by a plugin, and gives the
// lease to release at the end of the run ("" for none).
type Source func(context.Context, Ref) (value []byte, lease string, err error)

// Run resolves the secrets of one run: the built-in backends itself, the
// others through Source, each reference at most once, the value cached in
// memory for the run and registered with Protect before anyone gets it. Only
// the token of an identity is asked for each time: it ends after minutes.
type Run struct {
	Builtin Resolver
	Source  Source       // nil until the plugins are open
	Protect func(string) // the redactor; may be nil in tests

	mu     sync.Mutex
	values map[Ref]*resolution
	leases map[string][]string
}

// resolution is one reference's value, once done is closed.
type resolution struct {
	done  chan struct{}
	value []byte
	err   error
}

// Resolve returns the value r names.
func (run *Run) Resolve(ctx context.Context, r Ref) ([]byte, error) {
	run.mu.Lock()
	if run.values == nil {
		run.values = map[Ref]*resolution{}
	}
	res, ok := run.values[r]
	if !ok {
		res = &resolution{done: make(chan struct{})}
		run.values[r] = res
		run.mu.Unlock()
		run.resolve(ctx, r, res)
	} else {
		run.mu.Unlock()
	}
	select {
	case <-res.done:
		return res.value, res.err
	case <-ctx.Done():
		return nil, fmt.Errorf("secret %s: %w", r, ctx.Err())
	}
}

// resolve reads a secret for the first caller that asks for it, and wakes the
// others through res.done. A value too large is refused. Before anybody can
// use the value it is given to Protect, which masks it in all output, and its
// lease is noted, to be released at the end of the run. A failure is
// forgotten, so that a later call tries again.
func (run *Run) resolve(ctx context.Context, r Ref, res *resolution) {
	defer close(res.done)
	var lease string
	switch {
	case Builtin(r.Backend):
		res.value, res.err = run.Builtin.Resolve(ctx, r)
	case run.Source == nil:
		res.err = fmt.Errorf("secret %s: %w", r, ErrPlugin)
	default:
		res.value, lease, res.err = run.Source(ctx, r)
		if res.err != nil {
			res.err = fmt.Errorf("secret %s: %w", r, res.err)
		}
	}
	if res.err == nil && len(res.value) > MaxSize {
		res.value, res.err = nil, fmt.Errorf("secret %s: larger than %d bytes", r, MaxSize)
	}
	run.mu.Lock()
	defer run.mu.Unlock()
	if res.err != nil || r.Backend == Identity {
		// a failure is not kept, so that a later call tries again, nor is a
		// token, which ends before the run may
		delete(run.values, r)
	}
	if res.err != nil {
		return
	}
	if run.Protect != nil {
		run.Protect(string(res.value))
	}
	if lease != "" {
		if run.leases == nil {
			run.leases = map[string][]string{}
		}
		run.leases[r.Backend] = append(run.leases[r.Backend], lease)
	}
}

// Settings resolves a secret of a plugin's settings: built-in backends only,
// so that no secret source depends on another, or on itself.
func (run *Run) Settings(ctx context.Context, r Ref) ([]byte, error) {
	if !Builtin(r.Backend) {
		return nil, fmt.Errorf("secret %s: a plugin's settings take env:, file: and identity: secrets only", r)
	}
	return run.Resolve(ctx, r)
}

// Leases are the leases the run's resolutions gave, by backend.
func (run *Run) Leases() map[string][]string {
	run.mu.Lock()
	defer run.mu.Unlock()
	out := make(map[string][]string, len(run.leases))
	for b, l := range run.leases {
		out[b] = append([]string(nil), l...)
	}
	return out
}

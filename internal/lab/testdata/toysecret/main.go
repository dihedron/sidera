// Toysecret serves the secret backend "toy" for the lab: the value of x is
// toy-value-x, its lease l-x. It appends what it is asked to the file named
// in its setting log, so a test can count the calls.
package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/dihedron/sidera/pkg/sdk"
)

type settings struct {
	Log string `sidera:"log,required"`
}

type source struct {
	mu  sync.Mutex
	log string
}

func (*source) Backends() []string { return []string{"toy"} }

// Resolve makes up a value from the location, and a lease to be released.
func (s *source) Resolve(_ context.Context, _, location string) ([]byte, string, error) {
	if err := s.note("resolve " + location); err != nil {
		return nil, "", err
	}
	return []byte("toy-value-" + location), "l-" + location, nil
}

func (s *source) Release(_ context.Context, leases []string) error {
	return s.note("release " + strings.Join(leases, ","))
}

// note adds a line to the log of the plugin, where the test reads what was
// asked of it.
func (s *source) note(line string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := os.OpenFile(s.log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("toysecret: %w", err)
	}
	if _, err := fmt.Fprintln(f, line); err != nil {
		_ = f.Close()
		return fmt.Errorf("toysecret: %w", err)
	}
	return f.Close()
}

// main serves a source of secrets whose values are made up, for the tests of
// the lab.
func main() {
	s := &source{}
	sdk.Serve(&sdk.Plugin{
		Name: "toy", Version: "0.1.0", Sidera: "[0.1.0,)",
		Config: sdk.Settings[settings](func(_ context.Context, c settings) error {
			s.log = c.Log
			return nil
		}),
		Secrets: s,
	})
}

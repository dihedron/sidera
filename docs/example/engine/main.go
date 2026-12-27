// Command engine runs a course from a Go program: it says what would change,
// and with -apply it makes the changes.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"

	"github.com/dihedron/sidera/pkg/engine"
)

// main applies or simulates the course named on the command line, and exits
// with the status that the sidera command would give.
func main() {
	apply := flag.Bool("apply", false, "make the changes")
	flag.Parse()
	// an interrupt ends the context, and with it the run
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Stdout, *apply, flag.Args()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		if e := (*engine.Error)(nil); errors.As(err, &e) {
			os.Exit(e.Kind.ExitCode()) //nolint:gocritic // nothing is left to clean up
		}
		os.Exit(1)
	}
}

// tag::run[]
func run(ctx context.Context, out io.Writer, apply bool, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: engine [-apply] FILE [NAME=VALUE...]")
	}
	file, params := args[0], map[string]string{}
	for _, a := range args[1:] {
		name, value, _ := strings.Cut(a, "=")
		params[name] = value
	}
	p, err := engine.Open(filepath.Dir(file), engine.Options{})
	if err != nil {
		return err
	}
	c, err := p.Course(ctx, file, "main")
	if err != nil {
		return err
	}
	for _, d := range c.Params {
		if _, given := params[d.Name]; d.Required && !given {
			return fmt.Errorf("%s asks for %s: %s", c.Label, d.Name, d.Doc)
		}
	}
	r := engine.Run{File: file, Mode: engine.Simulate, Params: params}
	r.Events = func(_ context.Context, e engine.Event) error {
		if e.Type == engine.OpEnd && e.Attrs["changed"] == true {
			_, err := fmt.Fprintf(out, "%s: %v\n%v", r.Mode, e.Attrs["op"], e.Attrs["diff"])
			return err
		}
		return nil
	}
	if apply {
		r.Mode = engine.Apply
	}
	did, err := p.Run(ctx, r)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "run %s: %d changed, main returned %v\n", did.RunID, did.Changed, did.Value)
	return err
}

// end::run[]

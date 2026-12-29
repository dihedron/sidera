// Package logbook is the logbook object of the command line: sidera
// logbook list | show | diff | discard, over the run records of spec §11.
package logbook

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/dihedron/sidera/internal/config"
	"github.com/dihedron/sidera/internal/durability/dbos"
	"github.com/dihedron/sidera/internal/event"
	"github.com/dihedron/sidera/internal/exitcode"
	rec "github.com/dihedron/sidera/internal/logbook"
	"github.com/dihedron/sidera/internal/output"
	"github.com/dihedron/sidera/internal/plugin"
	"github.com/dihedron/sidera/internal/state"
)

// Stdout and Stderr are where the commands print; tests replace them.
var (
	Stdout io.Writer = os.Stdout
	Stderr io.Writer = os.Stderr
)

// Logbook groups the verbs on the logbook.
type Logbook struct {
	List    List    `command:"list" description:"List the run records, newest first"`
	Discard Discard `command:"discard" description:"Remove what the database holds of a run, which cannot be resumed then"`
	Show    Show    `command:"show" description:"Print the events of a run"`
	Diff    Diff    `command:"diff" description:"Compare the operation outcomes of two runs"`
}

// Dir is the option every verb shares.
type Dir struct {
	Dir string `long:"dir" value-name:"DIR" description:"Directory of the run records" default:".sidera/runs"`
}

// List lists the records.
type List struct {
	Dir
	state.Option
}

// Execute prints one line per run, and then the runs that can be resumed.
func (c *List) Execute([]string) error {
	runs, err := rec.List(c.Dir.Dir)
	if err != nil {
		return err
	}
	stopped, err := c.stopped()
	if err != nil {
		if c.State != "" {
			return err
		}
		// the records are here, whatever the database of the project does
		_, _ = fmt.Fprintf(Stderr, "warning: the runs that can be resumed are not known: %v\n", err)
	}
	if err := c.records(runs); err != nil || len(stopped) == 0 {
		return err
	}
	tw := tabwriter.NewWriter(Stdout, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "\nCAN BE RESUMED\tSTARTED\tLAST STEP")
	for _, r := range stopped {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\n", r.RunID, r.Started.UTC().Format(time.RFC3339), dash(r.Last))
	}
	return tw.Flush()
}

// database is the database of runs of the project.
func database(o state.Option) (dbos.Config, error) {
	root, err := plugin.Root(".")
	if err != nil {
		return dbos.Config{}, err
	}
	cfg, err := config.Load(root)
	if err != nil {
		return dbos.Config{}, err
	}
	return o.Resolve(context.Background(), root, cfg, false)
}

// stopped lists the runs in the database that did not end.
func (c *List) stopped() ([]dbos.RunInfo, error) {
	d, err := database(c.Option)
	if errors.Is(err, state.ErrNone) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	runs, err := dbos.List(ctx, d)
	return slices.DeleteFunc(runs, func(r dbos.RunInfo) bool { return r.Ended }), err
}

// Discard forgets a run.
type Discard struct {
	state.Option
	Args struct {
		RunID string `positional-arg-name:"RUN_ID" description:"The run, as logbook list names it" required:"yes"`
	} `positional-args:"yes" required:"yes"`
}

// Execute removes the run from the database; its record stays.
func (c *Discard) Execute([]string) error {
	if !event.ValidRunID(c.Args.RunID) {
		return exitcode.With(exitcode.Usage, fmt.Errorf("invalid run ID %q", c.Args.RunID))
	}
	d, err := database(c.Option)
	if err != nil {
		return exitcode.With(exitcode.Usage, err)
	}
	return dbos.Discard(context.Background(), d, c.Args.RunID)
}

// records writes the table of the runs, one line for each. The changes and
// failures are the sums over the hosts; a host that was not reached counts as
// a failure.
func (c *List) records(runs []rec.Summary) error {
	if len(runs) == 0 {
		_, err := fmt.Fprintf(Stdout, "no run records in %s\n", c.Dir.Dir)
		return err
	}
	tw := tabwriter.NewWriter(Stdout, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "RUN ID\tSTARTED\tDURATION\tSTATUS\tMODE\tCOURSE\tHOSTS\tCHANGED\tFAILED")
	for _, s := range runs {
		var changed, failed int
		for _, t := range s.Hosts {
			changed += t.Changed
			failed += t.Failed + t.Unreachable
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%d\t%d\t%d\n", s.RunID, s.Start.UTC().Format(time.RFC3339),
			(time.Duration(s.DurationMS) * time.Millisecond).String(), s.Status, dash(s.Mode), dash(s.Course), len(s.Hosts), changed, failed)
	}
	return tw.Flush()
}

// dash is what an empty cell of a table shows.
func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// Show prints the events of a run, as the run printed them.
type Show struct {
	Dir
	Output string `long:"output" short:"o" description:"Rendering: human, plain or json (default: human on a terminal, plain elsewhere)" choice:"human" choice:"plain" choice:"json"`
	Args   struct {
		RunID string `positional-arg-name:"RUN_ID" description:"The run, as logbook list names it" required:"yes"`
	} `positional-args:"yes" required:"yes"`
}

// Execute renders the stored stream.
func (c *Show) Execute([]string) error {
	events, err := rec.Events(c.Dir.Dir, c.Args.RunID)
	if err != nil {
		return err
	}
	sink, err := output.New(c.Output, Stdout)
	if err != nil {
		return exitcode.With(exitcode.Usage, err)
	}
	for _, e := range events {
		if err := sink.Write(e); err != nil {
			return err
		}
	}
	if err := sink.Close(); err != nil {
		return err
	}
	// the other renderings have the events themselves
	if hosts := rec.Classical(events); len(hosts) > 0 && output.Kind(c.Output, Stdout) == "human" {
		_, err = fmt.Fprintf(Stdout, "without a post-quantum key exchange: %s\n", strings.Join(hosts, ", "))
	}
	return err
}

// Diff compares two runs.
type Diff struct {
	Dir
	ExitCode bool `long:"exit-code" description:"Exit with status 1 when the runs differ"`
	Args     struct {
		A string `positional-arg-name:"RUN_A" description:"The first run" required:"yes"`
		B string `positional-arg-name:"RUN_B" description:"The run to compare with it" required:"yes"`
	} `positional-args:"yes" required:"yes"`
}

// Execute prints the operations whose outcome differs, then the hosts whose
// totals differ.
func (c *Diff) Execute([]string) error {
	a, err := rec.Events(c.Dir.Dir, c.Args.A)
	if err != nil {
		return err
	}
	b, err := rec.Events(c.Dir.Dir, c.Args.B)
	if err != nil {
		return err
	}
	diffs := rec.Diff(a, b)
	if len(diffs) == 0 {
		_, err := fmt.Fprintln(Stdout, "no differences")
		return err
	}
	var lines []string
	for _, d := range diffs {
		lines = append(lines, d.String())
	}
	sa, sb := rec.Summarize(a), rec.Summarize(b)
	hosts := map[string]bool{}
	for h := range sa.Hosts {
		hosts[h] = true
	}
	for h := range sb.Hosts {
		hosts[h] = true
	}
	var totals []string
	for h := range hosts {
		ta, tb := rec.Totals{}, rec.Totals{}
		if t := sa.Hosts[h]; t != nil {
			ta = *t
		}
		if t := sb.Hosts[h]; t != nil {
			tb = *t
		}
		if ta != tb {
			totals = append(totals, fmt.Sprintf("%s: %s -> %s", h, totalsString(ta), totalsString(tb)))
		}
	}
	slices.Sort(totals)
	out := strings.Join(lines, "\n") + "\n"
	if len(totals) > 0 {
		out += "\n" + strings.Join(totals, "\n") + "\n"
	}
	if _, err := io.WriteString(Stdout, out); err != nil {
		return err
	}
	if c.ExitCode {
		return exitcode.With(exitcode.Failed, nil)
	}
	return nil
}

func totalsString(t rec.Totals) string {
	return fmt.Sprintf("ok=%d changed=%d failed=%d unreachable=%d skipped=%d", t.OK, t.Changed, t.Failed, t.Unreachable, t.Skipped)
}

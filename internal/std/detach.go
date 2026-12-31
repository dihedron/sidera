package std

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/dihedron/sidera/pkg/sdk"
)

const (
	// keepOutput is how much of each output of a detached command stays on the
	// host: the engine's own limit, and a byte for it to see that more was said.
	keepOutput = 1<<20 + 1
	// longest is the limit of a detached command whose call has no deadline.
	longest = 7 * 24 * time.Hour
)

// Tests shorten them.
var (
	// waitFor is how long one script waits for the end of a command. Each is an
	// event of the run, and a session that a dead connection keeps from ending.
	waitFor = time.Minute
	// startFor is how long the start is tried again after a lost connection. A
	// host that was never there must not hold the run up for hours.
	startFor = time.Minute
	pause    = 3 * time.Second
)

// detached runs a script that does not depend on the connection: it goes on by
// itself on the host, for as long as the call may take, and this waits for its
// end. A call that a resumed run repeats waits for the script that the earlier
// one started; if that is not to be found, the error is of kind "lost".
func (e Env) detached(ctx sdk.Ctx, h sdk.Host, s sdk.Script) (*sdk.Output, error) {
	limit := longest
	if d, ok := ctx.Deadline(); ok {
		limit = min(limit, time.Until(d))
	}
	dir := tempdir(ctx)
	// first, so that nothing that starts is left to itself when the run ends
	if err := h.AtEnd(ctx, sdk.Script{Name: "detach_end", Text: text("detach_lib", "detach_end"), Args: []string{dir}}); err != nil {
		return nil, err
	}
	s.Text = text("detach_lib") + "sr__body() {\n" + s.Text + "\n}\n" + text("detach")
	s.Args = append([]string{dir, strconv.Itoa(int(limit.Seconds()) + 1), strconv.Itoa(keepOutput), flag(ctx.Again()), flag(len(s.Stdin) > 0)}, s.Args...)
	out, err := h.Exec(ctx, s)
	if passes(err) {
		if s.Args[3] == "0" {
			s.Args[3] = "2" // it may have begun a moment ago
		}
		until, cancel := context.WithTimeout(ctx, startFor)
		defer cancel()
		out, err = steady(until, h, s, err)
	}
	if err != nil {
		return nil, err
	}
	if err := out.Err(); err != nil {
		return nil, err
	}
	for became(out) != "lost" {
		out, err = steady(ctx, h, sdk.Script{Name: "detach_wait", Text: text("detach_lib", "detach_wait"), Args: []string{dir, strconv.Itoa(int(waitFor.Seconds()))}}, nil)
		if err != nil {
			return nil, err
		}
		switch became(out) {
		case "over":
			return out, nil
		case "late":
			return nil, sdk.Errorf("timeout", "the command was ended on the host: its time was up")
		case "running", "lost":
		default:
			return nil, out.Err()
		}
	}
	return nil, sdk.Errorf("lost", "the command is gone, and left no exit code: the host may have restarted, or somebody ended it")
}

// became is what one of the scripts of a detached command says of it.
func became(o *sdk.Output) string {
	for _, r := range o.Records {
		if r.Type == "out" && r.Key == "state" {
			return string(r.Value)
		}
	}
	return ""
}

// passes says whether an error may go away by itself: a lost connection, or a
// lease that another run took meanwhile.
func passes(err error) bool {
	var se *sdk.Error
	return errors.As(err, &se) && (se.Kind == "unreachable" || se.Kind == "host_leased")
}

// steady runs a script that may be repeated until it gets through. It gives up
// with the last error when ctx ends; last is that of an earlier try, if any.
func steady(ctx context.Context, h sdk.Host, s sdk.Script, last error) (*sdk.Output, error) {
	for {
		out, err := h.Exec(ctx, s)
		if !passes(err) {
			if err != nil && last != nil && ctx.Err() != nil {
				return nil, last // ctx ended in the middle of a try
			}
			return out, err
		}
		last = err
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(pause):
		}
	}
}

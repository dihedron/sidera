package course

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/dihedron/sidera/internal/state"
	"github.com/dihedron/sidera/pkg/engine"
)

// Resume goes on with a run that stopped.
type Resume struct {
	state.Option
	Modules
	Rerun    bool     `long:"rerun-inflight" description:"Run again the operations that were cut short and are not safe to repeat"`
	Approve  bool     `long:"approve" description:"Say yes to the question that the run waits with"`
	Refuse   bool     `long:"refuse" description:"Say no to it"`
	Comment  string   `long:"comment" value-name:"TEXT" description:"What to tell the course with the answer"`
	Params   []string `short:"p" long:"param" description:"A masked parameter of the run, which the database does not hold; repeatable" value-name:"NAME=VALUE"`
	Dir      string   `long:"dir" value-name:"DIR" description:"Directory of the logbook" default:".sidera/runs"`
	Output   string   `long:"output" short:"o" description:"Rendering: human, plain or json (default: human on a terminal, plain elsewhere)" choice:"human" choice:"plain" choice:"json"`
	Detailed bool     `long:"detailed-exitcode" description:"Exit 2 when the run succeeded and changed something"`
	Args     struct {
		RunID string `positional-arg-name:"RUN_ID" description:"The run, as logbook list names it" required:"yes"`
	} `positional-args:"yes" required:"yes"`
}

// Execute resumes the run; the exit status is that of course apply.
func (c *Resume) Execute([]string) error {
	given, err := parseParams(c.Params)
	if err != nil {
		return usage(err)
	}
	var answer *engine.Answer
	switch {
	case c.Approve && c.Refuse:
		return usage(errors.New("--approve and --refuse exclude each other"))
	case c.Approve || c.Refuse:
		answer = &engine.Answer{Yes: c.Approve, By: whoami(), Comment: c.Comment}
	case c.Comment != "":
		return usage(errors.New("--comment goes with --approve or --refuse"))
	}
	p, err := engine.Open(".", engine.Options{Offline: c.Offline, State: c.State})
	if err != nil {
		return exit(err)
	}
	return follow(c.Output, c.Detailed, c.Dir, c.State, func(ctx context.Context, a *asker) (*engine.Result, error) {
		r, err := p.Resume(ctx, engine.Resume{
			RunID: c.Args.RunID, RerunInFlight: c.Rerun, Params: given, Dir: c.Dir, SSHAgent: os.Getenv("SSH_AUTH_SOCK"), Events: a.Events, EventTimeout: untimed,
			Approve: a.Approve, Answer: answer,
		})
		if in := (*engine.InFlightError)(nil); errors.As(err, &in) {
			err = usage(fmt.Errorf("%w\nlook at them, then go on with --rerun-inflight, which does them again", err))
		}
		return r, err
	})
}

package course

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"strings"
	"sync"
	"time"

	"golang.org/x/term"

	"github.com/dihedron/sidera/internal/event"
	"github.com/dihedron/sidera/internal/output"
	"github.com/dihedron/sidera/pkg/engine"
)

// Stdin is where a person answers approve; tests replace it.
var Stdin io.Reader = os.Stdin

// interactive tells whether a person sits there: the question goes to Stderr,
// as Stdout may be a file with the events. Tests replace it.
var interactive = func() bool {
	in, ok := Stdin.(*os.File)
	out, to := Stderr.(*os.File)
	return ok && to && term.IsTerminal(int(in.Fd())) && term.IsTerminal(int(out.Fd()))
}

// asker puts the questions of a course to the person at the terminal. It is
// between the run and its output, so that the question comes after all that
// was done before it.
type asker struct {
	sink  event.Sink
	shown chan string // the last question whose op.start is shown

	once  sync.Once
	lines chan string // of Stdin; closed at its end
}

func newAsker(sink event.Sink) *asker {
	return &asker{sink: sink, shown: make(chan string, 1), lines: make(chan string)}
}

// Events shows an event.
func (a *asker) Events(_ context.Context, e engine.Event) error {
	err := a.sink.Write(e)
	if q, ok := e.Attrs["question"].(string); ok && e.Type == event.OpStart {
		select {
		case <-a.shown: // one that had its answer already
		default:
		}
		a.shown <- q
	}
	return err
}

// Approve asks on the terminal, or says that nobody can answer. The command
// line does not know who asked for a run or who sits there, so it cannot
// answer a question for a second person.
func (a *asker) Approve(ctx context.Context, q engine.Question) (answer engine.Answer, err error) {
	if q.SecondPerson {
		return answer, errors.New("the course wants a second person, and the command line cannot tell who answers: run it in sidera serve")
	}
	if !interactive() {
		return answer, engine.ErrNoAnswer
	}
	for shown := ""; shown != q.Step; {
		select {
		case shown = <-a.shown:
		case <-ctx.Done():
			return answer, ctx.Err()
		}
	}
	err = output.Aside(a.sink, func() error {
		answer, err = a.ask(ctx, q)
		return err
	})
	return answer, err
}

// ask is the dialogue: yes or no, where all but a yes is a no, and a comment.
func (a *asker) ask(ctx context.Context, q engine.Question) (engine.Answer, error) {
	say := func(format string, args ...any) { _, _ = fmt.Fprintf(Stderr, format, args...) }
	say("\n%s\n(waits until %s)\nApprove? [y/N] ", output.Safe(q.Message), q.Until.Local().Format(time.DateTime))
	yes, err := a.line(ctx)
	if err != nil {
		say("\n")
		return engine.Answer{}, err
	}
	say("Comment (may be empty): ")
	comment, err := a.line(ctx)
	if err != nil && !errors.Is(err, engine.ErrNoAnswer) {
		say("\n")
		return engine.Answer{}, err
	}
	yes = strings.ToLower(yes)
	return engine.Answer{Yes: yes == "y" || yes == "yes", By: whoami(), Comment: comment}, nil
}

// line is the next line of Stdin. Reading cannot be cancelled, so that one
// goroutine does it for the life of the process.
func (a *asker) line(ctx context.Context) (string, error) {
	a.once.Do(func() {
		go func() {
			defer close(a.lines)
			for s := bufio.NewScanner(Stdin); s.Scan(); {
				a.lines <- s.Text()
			}
		}()
	})
	select {
	case s, ok := <-a.lines:
		if !ok {
			return "", engine.ErrNoAnswer
		}
		return strings.TrimSpace(s), nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// whoami is the name under which an answer of this process is recorded.
func whoami() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return "unknown"
}

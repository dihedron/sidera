package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/dihedron/sidera/internal/serve/store"
	"github.com/dihedron/sidera/pkg/engine"
)

// command is something that an operation did on its host, as a page shows it.
type command struct {
	Line   string   // as a person would type it
	Typed  bool     // the line is one of a shell, and no words of ours
	Facts  []string // the user, the exit code, the time and the like
	Error  string
	Script string // the text that ran; empty if there is none, or it is the line
	Open   bool   // the script is the course's own, and not folded
}

// commands shows what an operation ran on its host: the scripts with their
// arguments, and the files that it wrote and read. The path has the place of the
// event that ended the operation.
func (s *server) commands(w http.ResponseWriter, r *http.Request, by *asker) error {
	events, err := s.eventsOf(r, by)
	if err != nil {
		return err
	}
	list, err := commandsOf(events)
	if err == nil {
		s.render(w, r, http.StatusOK, "run", "commands", list)
	}
	return err
}

// eventsOf are the events of what an operation did, by the place of its end in
// the path.
func (s *server) eventsOf(r *http.Request, by *asker) ([]store.Event, error) {
	n, err := id(r)
	if err != nil {
		return nil, err
	}
	at, err := store.ParsePlace(r.PathValue("event"))
	if err != nil {
		return nil, err
	}
	return s.Store.Actions(r.Context(), s.Account, by.Actor, n, at)
}

// commandsOf makes the lines of the page from the exec events of an operation
// and the script events that they name.
func commandsOf(events []store.Event) (list []command, err error) {
	texts := map[string]string{}
	for _, raw := range events {
		var e struct {
			Type  engine.EventType `json:"type"`
			Attrs struct {
				Op, Become, Error, Text, Script, Interpreter string
				Hash                                         string `json:"script_sha256"`
				Args, Env, Features                          []string
				Stdin                                        int64 `json:"stdin_bytes"`
				Code                                         *int  `json:"exit_code"`
				Took                                         int64 `json:"duration_ms"`
				Put, Get, Mode, Owner                        string
				Bytes                                        int64
			} `json:"attrs"`
		}
		if err := json.Unmarshal(raw.Event, &e); err != nil && e.Type != engine.Request {
			return nil, fmt.Errorf("the event %d.%d: %w", raw.Part, raw.Seq, err)
		}
		a := e.Attrs
		if e.Type == engine.Script {
			texts[a.Hash] = a.Text
			continue
		}
		if e.Type != engine.Exec {
			continue
		}
		c := command{Error: a.Error}
		fact := func(show bool, format string, args ...any) {
			if show {
				c.Facts = append(c.Facts, fmt.Sprintf(format, args...))
			}
		}
		fact(a.Become != "", "as %s", a.Become)
		switch {
		case a.Put != "":
			c.Line = "write " + a.Put
			fact(true, "%d bytes", a.Bytes)
			fact(a.Mode != "", "mode %s", a.Mode)
			fact(a.Owner != "", "owner %s", a.Owner)
		case a.Get != "":
			c.Line = "read " + a.Get
			fact(true, "%d bytes", a.Bytes)
		case len(a.Features) > 0:
			c.Line = "look for the tools " + strings.Join(a.Features, ", ")
		default:
			c.script(a.Op, a.Script, a.Args, texts[a.Hash], fact)
			fact(a.Interpreter == "bash", "with bash")
			fact(len(a.Env) > 0, "with the variables %s", strings.Join(a.Env, ", "))
			fact(a.Stdin > 0, "%d bytes on standard input", a.Stdin)
		}
		if a.Code != nil {
			fact(true, "exit code %d", *a.Code)
		} else if a.Hash != "" { // the host was in use, or the connection broke
			fact(true, "it did not run, or how it ended is not known")
		}
		fact(true, "%s", (time.Duration(a.Took) * time.Millisecond).String())
		list = append(list, c)
	}
	return list, nil
}

// script fills in a command that is a script. The operations of cmd run what the
// course gave them, which a person wants to see first; the scripts of their own
// take the directory as the first argument.
func (c *command) script(op, name string, args []string, text string, fact func(bool, string, ...any)) {
	c.Typed = true
	if op == "cmd.raw" {
		c.Line = text
		return
	}
	c.Script = text
	if own := strings.HasPrefix(op, "cmd."); own && len(args) > 0 {
		fact(args[0] != "", "in %s", args[0])
		args, c.Open = args[1:], op != "cmd.run"
	}
	if op != "cmd.run" {
		args = append([]string{name}, args...)
	}
	words := make([]string, len(args))
	for i, a := range args {
		words[i] = word(a)
	}
	c.Line = strings.Join(words, " ")
}

var plain = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// word quotes an argument for a shell, if it has to be.
func word(arg string) string {
	if plain.MatchString(arg) {
		return arg
	}
	return "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
}

// Package engine runs the courses of a sidera project from a Go program, as
// the sidera command does: it is what the command itself uses.
//
//	p, err := engine.Open("/srv/ops", engine.Options{})
//	c, err := p.Course(ctx, "/srv/ops/main.star", "")        // what it asks for
//	r, err := p.Run(ctx, engine.Run{File: "/srv/ops/main.star", Mode: engine.Simulate})
//
// A course runs code in this process and with its rights (the operations of
// local, and the plugins, which it starts). A program that does not trust its
// courses runs them in a process of their own, with fewer rights.
//
// Relative paths are those of the process, and so are the environment
// variables that secret references (env:NAME) name. Several runs can go on at
// once.
package engine

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/dihedron/sidera/internal/config"
	"github.com/dihedron/sidera/internal/durability/dbos"
	"github.com/dihedron/sidera/internal/exitcode"
	"github.com/dihedron/sidera/internal/lang"
	"github.com/dihedron/sidera/internal/plugin"
	"github.com/dihedron/sidera/internal/project"
	"github.com/dihedron/sidera/internal/state"
	"github.com/dihedron/sidera/pkg/semver"
)

// Options say how a project is used.
type Options struct {
	// Offline fetches no module from Git: the vendored copies and the cache only.
	Offline bool
	// MaxSteps is the step budget of each Starlark thread; 0 is the usual one.
	MaxSteps uint64
	// State is the PostgreSQL database that records runs, in place of
	// state.url of sidera.yaml; "none" for no database.
	State string
	// StateKey, 32 bytes, seals what the database holds. With it, State,
	// StatePassword and StateKey stand in for all of state in sidera.yaml.
	StateKey      []byte
	StatePassword string
	// Token gives the token of a secret("identity:AUDIENCE"), which says who
	// runs, in place of the agent that identity.spiffe of sidera.yaml names.
	Token func(ctx context.Context, audience string) ([]byte, error)
	// Purpose is what a run is for, such as a voyage. It follows the ID of the
	// run in the SSH certificates that sidera asks for, and so in the log of a
	// host.
	Purpose string
}

// Project is a directory with courses, and with sidera.yaml and sidera.lock.
type Project struct {
	root string
	o    Options
}

// Open finds the project that dir is in, and checks its sidera.yaml.
func Open(dir string, o Options) (*Project, error) {
	root, err := plugin.Root(dir)
	if err != nil {
		return nil, usage(err)
	}
	if o.MaxSteps == 0 {
		o.MaxSteps = lang.DefaultMaxSteps
	}
	p := &Project{root: root, o: o}
	_, err = p.config()
	return p, err
}

// config reads the settings: each run has its own, which it may change.
func (p *Project) config() (*config.Config, error) {
	cfg, err := config.Load(p.root)
	return cfg, usage(err)
}

// Root is the directory of the project.
func (p *Project) Root() string { return p.root }

// Param is a parameter that a course declares.
type Param struct {
	Name     string   `json:"name"`
	Type     string   `json:"type"`
	Values   []string `json:"values,omitempty"` // the only ones it takes, if it says so
	Required bool     `json:"required"`
	// Default is plain data; of a secret, its reference.
	Default any    `json:"default,omitempty"`
	Doc     string `json:"doc,omitempty"`

	source string
}

// Source is the default as the course writes it, in Starlark.
func (p Param) Source() string { return p.source }

// Module is a module that a course loads, or the course itself, with what it
// declares that it needs (REQUIRES and TOOLS). Versions are ranges.
type Module struct {
	Label    string            `json:"label"`
	Sidera   string            `json:"sidera,omitempty"`
	Plugins  map[string]string `json:"plugins,omitempty"`
	Modules  map[string]string `json:"modules,omitempty"`
	Tools    []string          `json:"tools,omitempty"`          // that every host must have
	Optional []string          `json:"optional_tools,omitempty"` // that it uses where they are
	Packages []string          `json:"packages,omitempty"`       // that it may install
	// Operations are those that its source names and the entry function of the
	// course may reach, called or not: what it may do.
	Operations []Operation `json:"operations,omitempty"`
}

// Operation is an operation that a module may call: its name, its effect
// (reads, ensures or acts), where that is (hosts, API or controller), and
// whether the effect is claimed by the author of the script it runs.
type Operation = lang.Use

// Course is what a course says of itself.
type Course struct {
	Label string `json:"label"`
	Entry string `json:"entry"`
	// Summary is what the course does, in a sentence, and Doc all that its
	// author says of it; empty if the author says nothing.
	Summary  string   `json:"summary"`
	Doc      string   `json:"doc"`
	Params   []Param  `json:"params"`
	Modules  []Module `json:"modules"`
	Warnings []string `json:"warnings"`
}

// Effects says in a line what the course and the modules it loads may do, and
// where: "only reads on hosts", or "acts on hosts; ensures on controller".
func (c *Course) Effects() string {
	var all []Operation
	for _, m := range c.Modules {
		all = append(all, m.Operations...)
	}
	return lang.Summary(all, false)
}

// Effects says in a line what the module itself may do and where, with the
// operations.
func (m Module) Effects() string { return lang.Summary(m.Operations, true) }

// Course loads a course and checks it without running it, as sidera course
// preflight does. An empty entry is "main". With an error, the course has its
// warnings only.
func (p *Project) Course(ctx context.Context, file, entry string) (*Course, error) {
	cfg, err := p.config()
	if err != nil {
		return nil, err
	}
	git, err := project.Git(ctx, p.root, cfg, p.o.Offline)
	if err != nil {
		return nil, usage(err)
	}
	var plugins *plugin.Set
	l, err := lang.NewLoader(lang.LoaderOptions{Root: p.root, Ops: project.Ops(&plugins), MaxSteps: p.o.MaxSteps, Git: git})
	if err != nil {
		return nil, usage(err)
	}
	defer func() { _ = l.Close() }()
	out := &Course{Params: []Param{}, Modules: []Module{}, Warnings: []string{}}
	plugins, err = plugin.Open(ctx, plugin.Options{
		Root: p.root, Manifests: true, Check: project.Check(l, file), Warn: func(msg string) { out.Warnings = append(out.Warnings, msg) },
	})
	if err != nil {
		return out, usage(err)
	}
	defer plugins.Close()
	c, err := lang.Lint(l, file, entry, plugins.Registry)
	if err != nil {
		return out, usage(err)
	}
	out.Label, out.Entry, out.Warnings = c.Label, c.Entry, append(out.Warnings, c.Warnings...)
	out.Summary, out.Doc = c.Summary, c.Doc
	labels := l.Modules()
	slices.Sort(labels)
	for _, label := range labels {
		m := module(l, label)
		m.Operations = c.Uses[label]
		out.Modules = append(out.Modules, m)
	}
	if c.Params != nil {
		for _, d := range c.Params.Describe() {
			out.Params = append(out.Params, Param{Name: d.Name, Type: d.Type, Values: d.Values, Required: d.Required, Default: d.Plain, Doc: d.Doc, source: d.Default})
		}
	}
	return out, nil
}

// module describes the module label from what its file declares with requires
// and tools.
func module(l *lang.Loader, label string) Module {
	m := Module{Label: label}
	if r := l.RequiresOf(label); r != nil {
		if !r.Sidera.IsZero() {
			m.Sidera = r.Sidera.String()
		}
		m.Plugins, m.Modules = ranges(r.Plugins), ranges(r.Modules)
	}
	if t := l.ToolsOf(strings.TrimPrefix(label, "//")); t != nil {
		m.Tools, m.Optional, m.Packages = t.Required, t.Optional, t.Packages
	}
	return m
}

// ranges are the version ranges as text.
func ranges(of map[string]semver.Range) map[string]string {
	out := make(map[string]string, len(of))
	for name, r := range of {
		out[name] = r.String()
	}
	return out
}

// Kind says what became of a run that did not succeed.
type Kind string

// The kinds of an Error.
const (
	Usage        Kind = "usage"        // refused before anything ran: options, settings, plugins, the course
	Incompatible Kind = "incompatible" // refused too: a declared version does not fit
	Away         Kind = "away"         // refused too: the database does not answer, and trying again may help
	Failed       Kind = "failed"
	Aborted      Kind = "aborted"     // stopped by its deadline, its step budget or its context
	Interrupted  Kind = "interrupted" // stopped before its end: Project.Resume goes on with it
)

// ExitCode is the exit status that the sidera command gives for k.
func (k Kind) ExitCode() int {
	switch k {
	case "":
		return exitcode.OK
	case Usage, Incompatible, Away:
		return exitcode.Usage
	case Aborted, Interrupted:
		return exitcode.Aborted
	default:
		return exitcode.Failed
	}
}

// Error is an error with its kind. That of a run has its secrets masked.
type Error struct {
	Kind Kind
	Err  error
}

func (e *Error) Error() string { return e.Err.Error() }
func (e *Error) Unwrap() error { return e.Err }

// InFlightError is why a run is not resumed: these operations were cut short,
// and are not safe to repeat. Resume.RerunInFlight repeats them.
type InFlightError = dbos.InFlightError

// The other reasons for which Resume refuses a run.
var (
	ErrBusy       = dbos.ErrBusy       // another process works on it
	ErrUnknownRun = dbos.ErrUnknownRun // the database does not have it: nothing of it was done
	ErrRunEnded   = dbos.ErrRunEnded
)

// database is where the runs are recorded, or state.ErrNone.
func (p *Project) database(ctx context.Context, cfg *config.Config) (dbos.Config, error) {
	if p.o.StateKey == nil {
		return (state.Option{State: p.o.State}).Resolve(ctx, p.root, cfg, true)
	}
	if p.o.State == "" {
		return dbos.Config{}, errors.New("a StateKey without State, the database that it is for")
	}
	return dbos.Config{URL: p.o.State, Password: p.o.StatePassword, Key: p.o.StateKey}, nil
}

// usage gives err its kind; nil stays nil.
func usage(err error) error {
	if err == nil {
		return nil
	}
	return &Error{Kind: refused(err), Err: err}
}

// refused is the kind of an error met before anything ran: versions that do
// not fit, a database that does not answer, or else a wrong use.
func refused(err error) Kind {
	if in := (*lang.Incompatible)(nil); errors.As(err, &in) {
		return Incompatible
	}
	if errors.Is(err, dbos.ErrAway) {
		return Away
	}
	return Usage
}

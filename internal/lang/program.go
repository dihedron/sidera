// Package lang is the language runtime of spec §3 and §4: modules in
// standard Starlark, loaded once and frozen; the engine types (context,
// fleet, host, hostset, secret, outcome, perhost, future, records); and
// the builtins, with the concurrency builtins bridged to the scheduler.
//
// Programs cannot loop forever (no while, no recursion, a step budget per
// thread, deadlines through the scheduler) and see no clock, randomness,
// environment or file system: only what ctx and operations give them.
package lang

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"path/filepath"
	"strings"
	"time"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"

	"github.com/dihedron/sidera/internal/durability"
	"github.com/dihedron/sidera/internal/event"
	"github.com/dihedron/sidera/internal/fleet"
	"github.com/dihedron/sidera/internal/sched"
	"github.com/dihedron/sidera/internal/secret"
)

// DefaultEntry is the function a course runs when none is named.
const DefaultEntry = "main"

// ErrParams marks a parameter the command line got wrong.
var ErrParams = errors.New("invalid parameters")

// Program is a loaded entry module and the function that a run calls.
type Program struct {
	Label  string
	Entry  string
	Params *Params
	// Warnings are what Lint found that does not stop a run.
	Warnings []string
	// Uses are the operations that the entry function may reach, by the label
	// of the module that names them; Lint finds them.
	Uses map[string][]Use
	// Summary and Doc are what the course says of itself; Lint reads them.
	Summary, Doc string
	fn           *starlark.Function
	loader       *Loader
}

// Load loads the module in file (under the loader's root), with its whole
// load graph, and checks that entry is a function of one parameter (ctx)
// and that PARAMS, if any, comes from params().
func Load(l *Loader, file, entry string) (*Program, error) {
	if entry == "" {
		entry = DefaultEntry
	}
	label, err := l.Label(file)
	if err != nil {
		return nil, err
	}
	g, err := l.Load(label)
	if err != nil {
		return nil, err
	}
	p := &Program{Label: label, Entry: entry, loader: l}
	v, ok := g[entry]
	if !ok {
		return nil, fmt.Errorf("%s: no function %s", label, entry)
	}
	fn, ok := v.(*starlark.Function)
	if !ok || fn.NumParams() != 1 || fn.HasVarargs() || fn.HasKwargs() {
		return nil, fmt.Errorf("%s: %s must be a function of one parameter, ctx", label, entry)
	}
	p.fn = fn
	if v, ok := g["PARAMS"]; ok {
		ps, ok := v.(*Params)
		if !ok {
			return nil, fmt.Errorf("%s: PARAMS must be made by params(...), not %s", label, v.Type())
		}
		p.Params = ps
	}
	return p, nil
}

// RunOptions configure one run of a program.
type RunOptions struct {
	RunID string
	Now   time.Time
	// Secret makes the keys of calls: a resumed run has the one it started
	// with. Without one, the run draws its own.
	Secret   []byte
	Mode     string // "apply", "check" (simulate) or TestMode
	Params   map[string]string
	Fleet    *fleet.Fleet
	Events   Events
	Logger   *slog.Logger
	MaxSteps uint64
	Sched    sched.Options
	// Resolve reads a secret, when an operation needs its value.
	Resolve func(context.Context, secret.Ref) ([]byte, error)
	// Protect registers a secret's value with the redactor, before anything
	// else sees it.
	Protect func(value string)
	// Reach returns once a host accepts an SSH login and the condition
	// holds there, or the context ends.
	Reach func(context.Context, *fleet.Host, Condition) error
	// Approve puts a question of the course to a person, and returns with the
	// answer. Its context ends when the time for an answer is over, and may be
	// over already when it is called: an answer that was given in time still
	// counts. Nil: approve fails.
	Approve func(context.Context, Question) (Answer, error)
	// Sleep waits in retry; tests replace it.
	Sleep func(context.Context, time.Duration) error
	// Registry names the operations mock.op may mock, in TestMode.
	Registry *Registry
	// Features looks for tools on a host, for the required TOOLS of the
	// modules (.specs/sidera-module-tools.md §4.3); nil looks for none.
	Features func(context.Context, *fleet.Host, []string) (map[string]string, error)
	// Replayed is told of each host that a resumed run has a recorded result
	// of, instead of working there again; may be nil.
	Replayed func(*fleet.Host)
}

// NewSecret draws the secret of a run.
func NewSecret() []byte {
	b := make([]byte, sha256.Size)
	_, _ = rand.Read(b) // it never fails
	return b
}

// Run binds the parameters and runs the entry function as the main task.
// The value main returns is frozen.
func (p *Program) Run(ctx context.Context, o RunOptions) (starlark.Value, error) {
	params, err := p.Params.Bind(o.Params)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrParams, err)
	}
	if o.Fleet == nil {
		inv, err := fleet.NewBuilder().Build()
		if err != nil {
			return nil, err
		}
		o.Fleet = inv
	}
	if o.Mode == "" {
		o.Mode = "apply"
	}
	r := newRuntime(o.Events, o.Logger, o.MaxSteps, o.Sleep)
	r.setMode(o.Mode, o.RunID)
	r.registry = o.Registry
	if p.loader != nil {
		r.moduleDir, r.readFrom = p.loader.FileDir, p.loader.readFrom
		r.moduleTools, r.readFile = p.loader.ToolsOf, p.loader.read
	}
	r.features, r.replayed = o.Features, o.Replayed
	r.inv = o.Fleet
	if r.secret = o.Secret; len(r.secret) == 0 {
		r.secret = NewSecret()
	}
	r.resolve, r.protect, r.reach, r.approve = o.Resolve, o.Protect, o.Reach, o.Approve
	defer r.closeEndpoints(ctx)
	so := o.Sched
	so.Events, so.Logger = o.Events, o.Logger
	s, err := sched.New(so)
	if err != nil {
		return nil, err
	}
	cv := attrs("context", map[string]starlark.Value{
		"params": params,
		"fleet":  &Fleet{r: r},
		"mode":   starlark.String(o.Mode),
		"run_id": starlark.String(o.RunID),
		"now":    starlark.String(o.Now.UTC().Format(time.RFC3339)),
	})
	v, err := s.Run(ctx, durability.RunSpec{RunID: o.RunID, Check: o.Mode == "check"}, func(c context.Context, tk *sched.Task) (any, error) {
		return r.call(c, tk, p.fn, starlark.Tuple{cv}, nil)
	})
	if err != nil {
		if r.budget.Load() {
			return nil, fmt.Errorf("%w: %w", ErrBudget, err)
		}
		return nil, err
	}
	sv, _ := v.(starlark.Value)
	if sv == nil {
		sv = starlark.None
	}
	if r.testing() && r.unmocked != "" {
		return nil, errors.New(r.unmocked)
	}
	if r.checking() {
		if err := r.errTrapped("the course's end"); err != nil {
			return nil, err
		}
		// no marker leaves the run: Unknowns become {"unknown": origin}
		if len(r.unknownsIn(sv)) > 0 {
			plain, err := FromStarlark(sv, MaskSecrets)
			if err != nil {
				return nil, err
			}
			if sv, err = ToStarlark(r.describe(plain)); err != nil {
				return nil, err
			}
			sv.Freeze()
		}
	}
	return sv, nil
}

// Fleet is ctx.fleet: the frozen fleet, narrowed by --limit.
type Fleet struct{ r *runtime }

var _ starlark.HasAttrs = (*Fleet)(nil)

func (i *Fleet) String() string        { return "fleet()" }
func (i *Fleet) Type() string          { return "fleet" }
func (i *Fleet) Freeze()               {}
func (i *Fleet) Truth() starlark.Bool  { return true }
func (i *Fleet) Hash() (uint32, error) { return 0, errors.New("a fleet cannot be hashed") }
func (i *Fleet) AttrNames() []string {
	return []string{"all", "group", "groups", "host", "limit", "select"}
}

// Attr gives a course the ways to choose hosts: all, select, group and host,
// with the names of the groups and the expression of --limit. A choice of no
// hosts is allowed but gives a warning; a group or a host that is not there
// is an error, as it is most likely a wrong name.
func (i *Fleet) Attr(name string) (starlark.Value, error) {
	inv := i.r.inv
	set := func(thr *starlark.Thread, what string, s fleet.HostSet) (starlark.Value, error) {
		if s.Len() == 0 {
			i.r.emit(taskID(thr), event.Warn, map[string]any{"msg": "selection is empty", "selection": what, "site": site(thr, 1)})
		}
		return i.r.hostSet(s)
	}
	switch name {
	case "all":
		return starlark.NewBuiltin("all", func(thr *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 0); err != nil {
				return nil, err
			}
			return set(thr, "all()", inv.All())
		}), nil
	case "select":
		return starlark.NewBuiltin("select", func(thr *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			var expr string
			if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &expr); err != nil {
				return nil, err
			}
			s, err := inv.Select(expr)
			if err != nil {
				return nil, err
			}
			return set(thr, expr, s)
		}), nil
	case "group":
		return starlark.NewBuiltin("group", func(thr *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			var g string
			if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &g); err != nil {
				return nil, err
			}
			if !contains(inv.Groups(), g) {
				return nil, fmt.Errorf("group: no group %q", g)
			}
			return set(thr, "group:"+g, inv.Group(g))
		}), nil
	case "host":
		return starlark.NewBuiltin("host", func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			var n string
			if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &n); err != nil {
				return nil, err
			}
			h := inv.Host(n)
			if h == nil || !inv.All().Contains(h) {
				return nil, fmt.Errorf("host: no host %q in the fleet (or outside --limit)", n)
			}
			i.r.mu.Lock()
			defer i.r.mu.Unlock()
			return i.r.hosts.get(h)
		}), nil
	case "groups":
		gs := inv.Groups()
		t := make(starlark.Tuple, len(gs))
		for k, g := range gs {
			t[k] = starlark.String(g)
		}
		return t, nil
	case "limit":
		return starlark.String(inv.LimitExpr()), nil
	}
	return nil, nil
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// Lint loads the program and reports what is wrong without running it: the
// load graph, the entry function, PARAMS, and the static checks of every
// module of the project (.specs/sidera-preflight.md): its operation calls
// against reg, which may be nil, and its futures.
func Lint(l *Loader, file, entry string, reg *Registry) (*Program, error) {
	p, err := Load(l, file, entry)
	if err != nil {
		return nil, err
	}
	c := checker{reg: reg, dir: l.dir, warn: func(msg string) { p.Warnings = append(p.Warnings, msg) }, spaces: func(label, name string) string {
		if m := l.cache[label]; m != nil {
			if ns, ok := m.globals[name].(*starlarkstruct.Module); ok && reg.reExport(ns) {
				return ns.Name
			}
		}
		return ""
	}}
	mods := map[string]*source{}
	var errs []error
	for _, m := range l.Modules() {
		file, mc := "", c
		if rel, ok := strings.CutPrefix(m, "//"); ok {
			file = rel
		} else if dir, ok := l.FileDir(m); ok {
			gl, _ := ParseGit(m) // FileDir parsed it
			file, mc.dir, mc.git = path.Join(dir, gl.Path), filepath.Join(l.dir, filepath.FromSlash(dir)), true
		} else {
			continue
		}
		src, err := l.read(file)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", m, err))
			continue
		}
		name := file
		if mc.git {
			name = m
		}
		if m == p.Label {
			p.Summary, p.Doc = aboutCourse(name, src, p.Entry)
		}
		mc.tools, mc.checked = l.ToolsOf(name), checkedModule(name)
		errs = append(errs, mc.checkModule(name, src)...)
		if reg != nil {
			// a module that does not parse is an error of checkModule already
			if s, err := readSource(name, src); err == nil {
				mods[m] = s
			}
		}
	}
	if reg != nil {
		p.Uses = reach(mods, loaded{p.Label, p.Entry}, func(from, load string) string {
			to, _ := inside(from, load) // it loaded, so the label is good
			return to
		}, reg)
	}
	return p, errors.Join(errs...)
}

// Plain converts a value main returned for the run.end event: plain data
// when it has a plain form, its string otherwise; secrets are masked.
func Plain(v starlark.Value) any {
	if v == nil {
		return nil
	}
	p, err := FromStarlark(v, MaskSecrets)
	if err != nil {
		return v.String()
	}
	return p
}

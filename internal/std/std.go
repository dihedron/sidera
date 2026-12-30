// Package std is the plugin embedded in the binary (spec §6): the operations
// every server needs, over the same protocol as the other plugins, but in
// memory. Each works on any POSIX target; what differs between distributions
// is hidden in the scriptlets of sh/.
package std

import (
	"embed"
	"path/filepath"
	"strings"

	"github.com/dihedron/sidera/pkg/sdk"
)

// Name is the name of the embedded plugin.
const Name = "std"

// Env is what the operations know of the controller.
type Env struct {
	Version string
	Root    string // of the project: local paths start here
	RunDir  string // of the run record; empty without one
}

// local is a path on the controller.
func (e Env) local(path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(e.Root, path)
}

//go:embed sh/*.sh
var scripts embed.FS

// text joins embedded scriptlets.
func text(names ...string) string {
	var b strings.Builder
	for _, n := range names {
		s, err := scripts.ReadFile("sh/" + n + ".sh")
		if err != nil {
			panic(err) // a constant name: caught by the first test
		}
		b.Write(s)
	}
	return b.String()
}

//go:embed docs/*.md
var docs embed.FS

// doc is the documentation of an operation: what follows its heading,
// "# namespace.name", in the file of its namespace in docs/. It is in the
// format of the docstrings of a module (.specs/sidera-language-server.md §2).
func doc(op string) string {
	ns, _, _ := strings.Cut(op, ".")
	b, err := docs.ReadFile("docs/" + ns + ".md")
	_, after, ok := strings.Cut("\n"+string(b), "\n# "+op+"\n")
	if err != nil || !ok {
		panic("no documentation of " + op) // a constant name: caught by the first test
	}
	d, _, _ := strings.Cut(after, "\n# ")
	return strings.TrimSpace(d)
}

// Plugin returns the std plugin.
func Plugin(e Env) *sdk.Plugin {
	return &sdk.Plugin{
		Name: Name, Version: e.Version, Sidera: "[0.0.0,)", Doc: "The operations built into sidera",
		Namespaces: []sdk.Namespace{
			{Name: "cmd", Operations: cmdOps(e)},
			{Name: "file", Operations: fileOps(e)},
			{Name: "user", Operations: userOps()},
			{Name: "pkg", Operations: pkgOps()},
			{Name: "service", Operations: serviceOps()},
			{Name: "facts", Operations: factsOps()},
			{Name: "conn", Operations: connOps()},
			{Name: "system", Operations: systemOps()},
			{Name: "disk", Operations: diskOps()},
			{Name: "http", Operations: httpOps(e)},
			{Name: "local", Operations: localOps(e)},
		},
	}
}

// do runs one of the scriptlets and turns its failure into an error.
func do(ctx sdk.Ctx, h sdk.Host, s sdk.Script) (*sdk.Output, error) {
	if s.Text == "" {
		s.Text = text(s.Name)
	}
	out, err := h.Exec(ctx, s)
	if err != nil {
		return nil, err
	}
	if err := out.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// planned is an operation that ensures, whose plan is made here, from what the
// host reports; apply carries it out, and may complete the output.
func planned[In, Out any](name, doc string, plan func(sdk.Ctx, sdk.Host, In) (p sdk.Plan[Out], apply func(*Out) error, err error)) sdk.TargetOp[In, Out] {
	return sdk.TargetOp[In, Out]{
		Name: name, Doc: doc, Effect: sdk.Ensures,
		Check: func(ctx sdk.Ctx, h sdk.Host, in In) (sdk.Plan[Out], error) {
			p, _, err := plan(ctx, h, in)
			return p, err
		},
		Fused: func(ctx sdk.Ctx, h sdk.Host, in In) (sdk.Plan[Out], error) {
			p, apply, err := plan(ctx, h, in)
			if err == nil && p.Changed {
				err = apply(&p.Out)
			}
			return p, err
		},
	}
}

// scripted is an operation that ensures, which a scriptlet plans and carries out,
// with the vocabulary of change.sh.
func scripted[In, Out any](name, doc string, script func(In) (sdk.Script, error), read func(*sdk.Output) (Out, error)) sdk.Operation {
	run := func(mode string) func(sdk.Ctx, sdk.Host, In) (sdk.Plan[Out], error) {
		return func(ctx sdk.Ctx, h sdk.Host, in In) (p sdk.Plan[Out], err error) {
			s, err := script(in)
			if err != nil {
				return p, err
			}
			s.Args = append([]string{mode}, s.Args...)
			s.Text = text("change") + s.Text
			out, err := do(ctx, h, s)
			if err != nil {
				return p, err
			}
			p.Changed, p.Diff = out.Changed(), out.Diff()
			p.Out, err = read(out)
			return p, err
		}
	}
	return sdk.TargetOp[In, Out]{Name: name, Doc: doc, Effect: sdk.Ensures, Check: run("check"), Fused: run("apply")}
}

// query is an operation that reads.
func query[In, Out any](name, doc string, f func(sdk.Ctx, sdk.Host, In) (Out, error)) sdk.TargetOp[In, Out] {
	return sdk.TargetOp[In, Out]{
		Name: name, Doc: doc, Effect: sdk.Reads,
		Check: func(ctx sdk.Ctx, h sdk.Host, in In) (sdk.Plan[Out], error) {
			out, err := f(ctx, h, in)
			return sdk.Plan[Out]{Out: out}, err
		},
	}
}

// claimed marks an operation that runs a script of the course.
func claimed[In, Out any](o sdk.TargetOp[In, Out]) sdk.Operation {
	o.Claimed = true
	return o
}

func invalid(format string, args ...any) error {
	return sdk.Errorf("invalid_argument", format, args...)
}

// flag is a bool as the scriptlets take it.
func flag(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

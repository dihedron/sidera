package std

import (
	"bytes"
	"context"
	"os"
	"regexp"
	"slices"

	"github.com/dihedron/sidera/pkg/sdk"
)

// maxLocal caps a file of the controller that is read into memory.
const maxLocal = 16 << 20

type runIn struct {
	Argv      []string              `sidera:"argv,required" doc:"the command and its arguments, run without a shell"`
	Dir       sdk.Path              `sidera:"dir" doc:"directory to run it in"`
	Stdin     []byte                `sidera:"stdin" doc:"what the command reads on its standard input"`
	Env       map[string]string     `sidera:"env" doc:"environment variables"`
	SecretEnv map[string]sdk.Secret `sidera:"secret_env" doc:"environment variables that are secrets"`
	OK        []int                 `sidera:"ok_codes" doc:"exit codes that are a success (default: 0)"`
	Detach    bool                  `sidera:"detach" doc:"run it apart from the connection: if that is lost, or the run is resumed, the command goes on and is found again"`
}

type shIn struct {
	Script      string                `sidera:"script" doc:"the script, if it is one line; it stops at the first error, and has srlib"`
	Src         string                `sidera:"src,project_file" doc:"the script, a file of the project, instead of script; it is not copied to the host"`
	Args        []string              `sidera:"args" doc:"its arguments"`
	Interpreter string                `sidera:"interpreter,enum=sh|bash,default=sh" doc:"the shell that runs it; bash must be on the host"`
	Dir         sdk.Path              `sidera:"dir" doc:"directory to run it in"`
	Stdin       []byte                `sidera:"stdin" doc:"what the script reads on its standard input"`
	Env         map[string]string     `sidera:"env" doc:"environment variables"`
	SecretEnv   map[string]sdk.Secret `sidera:"secret_env" doc:"environment variables that are secrets"`
	OK          []int                 `sidera:"ok_codes" doc:"exit codes that are a success (default: 0)"`
	Detach      bool                  `sidera:"detach" doc:"run it apart from the connection: if that is lost, or the run is resumed, the script goes on and is found again"`
}

type queryIn struct {
	Script string   `sidera:"script" doc:"a script that only looks: it runs in check mode too"`
	Src    string   `sidera:"src,project_file" doc:"the script, a file of the project, instead of script"`
	Args   []string `sidera:"args" doc:"its arguments"`
	OK     []int    `sidera:"ok_codes" doc:"exit codes that are a success (default: 0)"`
}

type ensureIn struct {
	Check     string                `sidera:"check" doc:"a script that only looks, and exits with 0 if there is nothing to do"`
	Script    string                `sidera:"script" doc:"the script that makes the change; check must succeed after it"`
	Src       string                `sidera:"src,project_file" doc:"a file of the project that defines both, as the functions check and apply"`
	Args      []string              `sidera:"args" doc:"the arguments of both"`
	Env       map[string]string     `sidera:"env" doc:"environment variables of both"`
	SecretEnv map[string]sdk.Secret `sidera:"secret_env" doc:"environment variables of both that are secrets"`
}

type rawIn struct {
	Line string `sidera:"line,required" doc:"a command line for the login shell, without srlib or _become"`
	OK   []int  `sidera:"ok_codes" doc:"exit codes that are a success (default: 0)"`
}

type runOut struct {
	ExitCode int    `sidera:"exit_code" doc:"the exit code of the command"`
	Stdout   string `sidera:"stdout" doc:"its standard output"`
	Stderr   string `sidera:"stderr" doc:"its standard error"`
}

// cmdOps are the operations that run commands and scripts of the course. Only
// run, sh and raw act each time; query and ensure are what the author of the
// script says they are, so they are marked claimed.
func cmdOps(e Env) []sdk.Operation {
	return []sdk.Operation{
		sdk.TargetOp[runIn, runOut]{
			Name: "run", Doc: doc("cmd.run"), FoundAgain: "detach",
			Apply: func(ctx sdk.Ctx, h sdk.Host, in runIn, _ sdk.Plan[runOut]) (runOut, error) {
				if len(in.Argv) == 0 || in.Argv[0] == "" {
					return runOut{}, invalid("argv: no command")
				}
				return e.command(ctx, h, in.Argv[0], in.OK, in.Detach, sdk.Script{
					Name: "cmd_run", Text: text("cmd_run"), Args: append([]string{string(in.Dir)}, in.Argv...),
					Stdin: in.Stdin, Env: environment(in.Env, in.SecretEnv),
				})
			},
		},
		sdk.TargetOp[shIn, runOut]{
			Name: "sh", Doc: doc("cmd.sh"), FoundAgain: "detach",
			Apply: func(ctx sdk.Ctx, h sdk.Host, in shIn, _ sdk.Plan[runOut]) (runOut, error) {
				return e.shell(ctx, h, in)
			},
		},
		claimed(query("query", doc("cmd.query"), func(ctx sdk.Ctx, h sdk.Host, in queryIn) (runOut, error) {
			return e.shell(ctx, h, shIn{Script: in.Script, Src: in.Src, Args: in.Args, OK: in.OK})
		})),
		claimed(planned("ensure", doc("cmd.ensure"), e.ensure)),
		sdk.TargetOp[rawIn, runOut]{
			Name: "raw", Doc: doc("cmd.raw"),
			Apply: func(ctx sdk.Ctx, h sdk.Host, in rawIn, _ sdk.Plan[runOut]) (runOut, error) {
				return e.command(ctx, h, "raw", in.OK, false, sdk.Script{Name: "cmd_raw", Text: in.Line, Interpreter: "raw"})
			},
		},
	}
}

// The functions that a file for cmd.ensure defines.
var (
	checkFunc = regexp.MustCompile(`(?m)^[ \t]*check[ \t]*\(\)`)
	applyFunc = regexp.MustCompile(`(?m)^[ \t]*apply[ \t]*\(\)`)
)

// ensure makes a script idempotent: check decides, before and after.
func (e Env) ensure(ctx sdk.Ctx, h sdk.Host, in ensureIn) (p sdk.Plan[none], _ func(*none) error, err error) {
	look, change := sdk.Script{Name: "cmd_check", Text: in.Check}, sdk.Script{Name: "cmd_sh", Text: in.Script}
	what, after := "script", "check, after the script"
	switch {
	case in.Src == "" && in.Check != "" && in.Script != "":
	case in.Src != "" && in.Check == "" && in.Script == "":
		b, err := localScript(e.local(in.Src))
		if err != nil {
			return p, nil, err
		}
		if !checkFunc.Match(b) || !applyFunc.Match(b) {
			return p, nil, invalid("%s: want a script that defines the functions check and apply", in.Src)
		}
		what, after = in.Src, in.Src+": check, after apply"
		look = sdk.Script{Name: in.Src + ":check", Text: string(b) + "\ncheck \"$@\"\n"}
		change = sdk.Script{Name: in.Src + ":apply", Text: string(b) + "\napply \"$@\"\n"}
	default:
		return p, nil, invalid("want check and script, or src")
	}
	for _, s := range []*sdk.Script{&look, &change} {
		s.Text, s.Args, s.Env = text("cmd_sh")+s.Text, append([]string{""}, in.Args...), environment(in.Env, in.SecretEnv)
	}

	o, err := h.Exec(ctx, look)
	if err != nil {
		return p, nil, err
	}
	p.Changed = o.ExitCode != 0
	return p, func(*none) error {
		if _, err := e.command(ctx, h, what, nil, false, change); err != nil {
			return err
		}
		o, err := h.Exec(ctx, look)
		if err == nil && o.Err() != nil {
			err = prefixed(after, o.Err())
		}
		return err
	}, nil
}

// readLocal reads a file of the controller, of at most maxLocal bytes.
func readLocal(path string) ([]byte, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, sdk.Errorf("local_file", "%v", err)
	}
	if fi.Size() > maxLocal {
		return nil, sdk.Errorf("local_file", "%s: larger than %d bytes", path, maxLocal)
	}
	b, err := os.ReadFile(path) //nolint:gosec // the course names its files
	if err != nil {
		return nil, sdk.Errorf("local_file", "%v", err)
	}
	return b, nil
}

// localScript reads a script of the project. A checkout on Windows ends its
// lines with CRLF, on which sh fails with errors that do not say so.
func localScript(path string) ([]byte, error) {
	b, err := readLocal(path)
	return bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n")), err
}

// shell runs a script given as text or as a file, which then names it in
// events and errors.
func (e Env) shell(ctx sdk.Ctx, h sdk.Host, in shIn) (runOut, error) {
	if (in.Script == "") == (in.Src == "") {
		return runOut{}, invalid("want either script or src")
	}
	what, name := "script", "cmd_sh"
	if in.Src != "" {
		b, err := localScript(e.local(in.Src))
		if err != nil {
			return runOut{}, err
		}
		what, name, in.Script = in.Src, in.Src, string(b)
	}
	return e.command(ctx, h, what, in.OK, in.Detach, sdk.Script{
		Name: name, Text: text("cmd_sh") + in.Script, Args: append([]string{string(in.Dir)}, in.Args...),
		Interpreter: in.Interpreter, Stdin: in.Stdin, Env: environment(in.Env, in.SecretEnv),
	})
}

// environment joins the plain and the secret variables of a script; a secret
// wins over a plain variable of the same name. The names of the secrets are
// not secret.
func environment(plain map[string]string, secrets map[string]sdk.Secret) map[string]string {
	out := map[string]string{}
	for k, v := range plain {
		out[k] = v
	}
	for k, v := range secrets {
		out[k] = string(v)
	}
	return out
}

// command runs what the course asks for, apart from the connection if detach
// is set, and judges its exit code.
func (e Env) command(ctx sdk.Ctx, h sdk.Host, what string, ok []int, detach bool, s sdk.Script) (runOut, error) {
	exec := h.Exec
	if detach {
		exec = func(_ context.Context, s sdk.Script) (*sdk.Output, error) { return e.detached(ctx, h, s) }
	}
	r, err := exec(ctx, s)
	if err != nil {
		return runOut{}, err
	}
	if len(ok) == 0 {
		ok = []int{0}
	}
	if slices.Contains(ok, r.ExitCode) {
		return runOut{ExitCode: r.ExitCode, Stdout: string(r.Stdout), Stderr: string(r.Stderr)}, nil
	}
	err = r.Err()
	if err == nil { // 0, and not among the codes wanted
		err = sdk.Errorf("exit_code", "exit code 0")
	}
	return runOut{}, prefixed(what, err)
}

// prefixed puts what in front of an error, and keeps its kind.
func prefixed(what string, err error) error {
	kind := "error"
	if e, ok := err.(*sdk.Error); ok { //nolint:errorlint // made by sdk.Errorf, unwrapped
		kind = e.Kind
	}
	return sdk.Errorf(kind, "%s: %v", what, err)
}

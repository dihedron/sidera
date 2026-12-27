package lang

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// The commands a script runs, read from its syntax (.specs/sidera-module-tools.md
// §4.1): what a module may run is checked against them without a host.

// shellUse is a command a script runs, by name, at a line of the script.
type shellUse struct {
	name string
	line uint
	bash bool // read in the dialect of bash
}

func (u shellUse) String() string { return fmt.Sprintf("%s@%d", u.name, u.line) }

// shellFinding is what the script check cannot vouch for.
type shellFinding struct {
	line uint
	msg  string
}

func (f shellFinding) String() string { return fmt.Sprintf("line %d: %s", f.line, f.msg) }

// baseTools are /bin/sh and the required utilities of spec §10, which every
// target has: sh only fed a quoted here-document (call refuses the rest).
var baseTools = []string{"sh", "cat", "printf", "mkdir", "rmdir", "mv", "rm", "chmod", "chown", "ls", "sed", "awk", "od", "dd", "cut", "id", "date"}

// posixBuiltins are the special and regular builtins of POSIX sh, and those
// every shell sidera supports has (echo, local).
var posixBuiltins = []string{
	"break", ":", "continue", "exit", "export", "readonly", "return", "set", "shift", "times", "unset",
	"alias", "bg", "cd", "command", "false", "fc", "fg", "getopts", "hash", "jobs", "kill", "newgrp",
	"pwd", "read", "true", "type", "ulimit", "umask", "unalias", "wait", "printf", "echo", "test", "[", "local",
	"exec", "trap", // looked into below
}

var bashBuiltins = []string{"declare", "typeset", "let", "shopt", "mapfile", "readarray", "pushd", "popd", "dirs", "builtin", "caller", "compgen", "complete", "disown", "enable", "help", "history", "logout", "suspend"}

// runsCode are the commands that run code they are given as text.
var runsCode = []string{"eval", ".", "source", "sh", "bash", "dash", "ash", "ksh", "zsh", "busybox"}

// runsOthers are the commands that run commands named in their arguments.
var runsOthers = []string{"xargs", "nohup", "timeout", "nice", "ionice", "setsid", "stdbuf", "chroot", "su", "runuser", "watch", "parallel", "flock", "unshare", "nsenter", "chrt", "taskset", "numactl", "strace", "ltrace"}

// shellBase tells whether every module may run name: a builtin of the
// script's shell, a required utility or a function of srlib.
func shellBase(name string, bash bool) bool {
	return slices.Contains(baseTools, name) || slices.Contains(posixBuiltins, name) ||
		(bash && slices.Contains(bashBuiltins, name)) || strings.HasPrefix(name, "sr_")
}

// shellCommands parses a script in the dialect of sh (POSIX) or bash and
// returns the commands it runs, but the functions it defines, in the order
// of the text; and what it cannot read.
func shellCommands(text string, bash bool) ([]shellUse, []shellFinding) {
	s := &shellScan{bash: bash, funcs: map[string]bool{}}
	s.scan(text, 0)
	uses := s.uses[:0]
	for _, u := range s.uses {
		if !s.funcs[u.name] {
			uses = append(uses, u)
		}
	}
	return uses, s.finds
}

type shellScan struct {
	bash  bool
	funcs map[string]bool
	uses  []shellUse
	finds []shellFinding
	depth int
}

func (s *shellScan) find(line uint, format string, args ...any) {
	s.finds = append(s.finds, shellFinding{line, fmt.Sprintf(format, args...)})
}

// scan reads text whose first line is line offset+1 of the script.
func (s *shellScan) scan(text string, offset uint) {
	lang := syntax.LangPOSIX
	if s.bash {
		lang = syntax.LangBash
	}
	f, err := syntax.NewParser(syntax.Variant(lang)).Parse(strings.NewReader(text), "")
	if err != nil {
		var pe syntax.ParseError
		var le syntax.LangError
		if errors.As(err, &pe) {
			s.find(pe.Pos.Line()+offset, "%s", pe.Text)
			return
		}
		if e := le; errors.As(err, &e) {
			s.find(e.Pos.Line()+offset, "%s is not POSIX sh: use interpreter = \"bash\"", e.Feature)
			return
		}
		s.find(offset+1, "%v", err)
		return
	}
	syntax.Walk(f, func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.Stmt:
			if call, ok := n.Cmd.(*syntax.CallExpr); ok {
				if runs, body, at, ok := fedShell(call, n.Redirs); ok {
					line := call.Pos().Line() + offset
					for _, r := range runs {
						s.uses = append(s.uses, shellUse{r, line, s.bash})
					}
					was := s.bash
					s.bash = runs[len(runs)-1] == "bash"
					s.scan(body, at+offset)
					s.bash = was
					return false
				}
			}
		case *syntax.FuncDecl:
			if n.Name != nil {
				s.funcs[n.Name.Value] = true
			}
		case *syntax.CallExpr:
			if len(n.Args) > 0 {
				s.call(n.Args, n.Pos().Line()+offset)
			}
		}
		return true
	})
}

// literal is the text of a word made of literals and quoted literals only.
func literal(w *syntax.Word) (string, bool) {
	var b strings.Builder
	for _, p := range w.Parts {
		switch p := p.(type) {
		case *syntax.Lit:
			b.WriteString(p.Value)
		case *syntax.SglQuoted:
			b.WriteString(p.Value)
		case *syntax.DblQuoted:
			for _, q := range p.Parts {
				l, ok := q.(*syntax.Lit)
				if !ok {
					return "", false
				}
				b.WriteString(l.Value)
			}
		default:
			return "", false
		}
	}
	return b.String(), true
}

// call records the command of args, looking through command and exec.
func (s *shellScan) call(args []*syntax.Word, line uint) {
	name, ok := literal(args[0])
	if !ok || name == "" {
		s.find(line, "command name is not a literal")
		return
	}
	if strings.Contains(name, "/") {
		name = path.Base(name)
	}
	rest := args[1:]
	switch {
	case name == "command" || name == "exec":
		if len(rest) == 0 {
			if name == "command" {
				s.uses = append(s.uses, shellUse{name, line, s.bash})
			}
			return
		}
		if a, ok := literal(rest[0]); ok && name == "command" && (a == "-v" || a == "-V") {
			return
		}
		for len(rest) > 0 {
			if a, ok := literal(rest[0]); ok && strings.HasPrefix(a, "-") {
				rest = rest[1:]
				continue
			}
			break
		}
		if len(rest) > 0 {
			s.call(rest, line)
		}
		return
	case name == "sudo" || name == "doas":
		s.find(line, "%s is the engine's: use _become", name)
		return
	case slices.Contains(runsCode, name):
		s.find(line, "%s runs code that sidera cannot read: write the commands in the script", name)
		return
	case slices.Contains(runsOthers, name):
		s.find(line, "%s runs other commands, which sidera cannot read: run them directly", name)
		return
	case name == "env" && envRuns(rest):
		s.find(line, "env runs other commands, which sidera cannot read: set the variables in the script")
		return
	case name == "find" && findRuns(rest):
		s.find(line, "find -exec runs other commands, which sidera cannot read: loop over find's output")
		return
	}
	s.uses = append(s.uses, shellUse{name, line, s.bash})
	if name == "trap" && len(rest) > 1 {
		a, ok := literal(rest[0])
		switch {
		case !ok:
			s.find(line, "trap runs code that is not a literal")
		case a != "-" && a != "" && s.depth < 4:
			s.depth++
			s.scan(a, line-1)
			s.depth--
		}
	}
}

// envRuns tells whether env's arguments name a command after its options
// and assignments.
func envRuns(args []*syntax.Word) bool {
	for _, w := range args {
		a, ok := literal(w)
		if !ok {
			return true
		}
		if !strings.HasPrefix(a, "-") && !strings.Contains(a, "=") {
			return true
		}
	}
	return false
}

// findRuns says whether the arguments of find make it run a command.
func findRuns(args []*syntax.Word) bool {
	for _, w := range args {
		a, ok := literal(w)
		if !ok {
			continue
		}
		switch a {
		case "-exec", "-execdir", "-ok", "-okdir":
			return true
		}
	}
	return false
}

// fedShell recognises a shell that reads its program from a quoted
// here-document, `sh -s [ARG...] <<'EOF'`, which is a literal, read in the
// shell's dialect; and the same behind a wrapper of runsOthers, `unshare -m
// sh -s <<'EOF'`. It returns what it runs (the wrapper first), the program,
// and the line before the program's first.
func fedShell(call *syntax.CallExpr, redirs []*syntax.Redirect) (runs []string, body string, at uint, ok bool) {
	words := make([]string, 0, len(call.Args))
	for _, a := range call.Args {
		w, lit := literal(a)
		if !lit {
			break
		}
		words = append(words, w)
	}
	i := slices.IndexFunc(words, func(w string) bool { return w == "sh" || w == "bash" })
	if i < 0 || i+1 >= len(words) || words[i+1] != "-s" || (i > 0 && !slices.Contains(runsOthers, words[0])) {
		return nil, "", 0, false
	}
	for _, r := range redirs {
		if (r.Op != syntax.Hdoc && r.Op != syntax.DashHdoc) || r.Hdoc == nil || r.Word == nil {
			continue
		}
		if !quotedWord(r.Word) {
			return nil, "", 0, false
		}
		text, lit := literal(r.Hdoc)
		if !lit && len(r.Hdoc.Parts) > 0 {
			return nil, "", 0, false
		}
		if i > 0 {
			runs = append(runs, words[0])
		}
		return append(runs, words[i]), text, r.Word.Pos().Line(), true
	}
	return nil, "", 0, false
}

// quotedWord tells whether a here-document's delimiter is quoted, so that
// its body is not expanded.
func quotedWord(w *syntax.Word) bool {
	for _, p := range w.Parts {
		switch p.(type) {
		case *syntax.SglQuoted, *syntax.DblQuoted:
			return true
		}
	}
	return false
}

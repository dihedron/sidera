//go:build lab

package compare

import (
	"encoding/base64"
	"fmt"
	"math/rand/v2"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// maker makes a case at random. It keeps away from what is known to differ:
// the cases in cases/ have that.
type maker struct{ *rand.Rand }

func (r maker) one(of ...string) string { return of[r.IntN(len(of))] }

func (r maker) maybe(percent int) bool { return r.IntN(100) < percent }

// line is a line of few letters, so that they meet often.
func (r maker) line() string {
	return r.one("a", "b", "ab", "a=1", "a=2", " a", "a ", "", "# a", "é", "a.b", "\ta", `a\b`, "$a", "a'b", `a"b`)
}

// expression is one that RE2 and Python read alike.
func (r maker) expression() string {
	return r.one("^a", "a$", "^a=", "^$", "a.b", `a\.b`, "[ab]+", "^ *a", "(a|b)=", `^#\s*a`, "é", "z", "^.*$", `\$a`, "^a=[0-9]$", `\t`)
}

// file is a script that makes the file of the case.
func (r maker) file(lines []string) string {
	text := strings.Join(lines, "\n")
	if len(lines) > 0 {
		text += "\n"
	}
	return "echo " + base64.StdEncoding.EncodeToString([]byte(text)) + " | base64 -d >f; chmod " + r.one("644", "600", "4755", "444") + " f"
}

func (r maker) lines() []string {
	out := make([]string, r.IntN(7))
	for i := range out {
		out[i] = r.line()
	}
	return out
}

// call writes a call of sidera from pairs of names and values.
func call(op string, args ...any) string {
	var b strings.Builder
	b.WriteString(op + "(h")
	for i := 0; i < len(args); i += 2 {
		b.WriteString(", " + args[i].(string) + " = ")
		switch v := args[i+1].(type) {
		case bool:
			b.WriteString(map[bool]string{true: "True", false: "False"}[v])
		case string:
			b.WriteString(strconv.QuoteToGraphic(v))
		}
	}
	return b.String() + ")"
}

const path = "/srv/case/f"

// where chooses a place for something new, as the arguments of both.
func (r maker) where(s []any, a map[string]any, first bool) []any {
	e := r.expression()
	switch r.IntN(4) {
	case 0:
		a["insertafter"] = e
		return append(s, "after", e)
	case 1:
		if !first {
			// Ansible takes the last match for a block; firstmatch, which a
			// line has, is for its regexp too
			return s
		}
		a["insertbefore"], a["firstmatch"] = e, true
		return append(s, "before", e)
	}
	return s
}

func (r maker) fileLine() testCase {
	s, a := []any{"path", path}, map[string]any{"path": path}
	line := r.line()
	if r.maybe(25) {
		s, a["state"] = append(s, "state", "absent"), "absent"
		if e := r.expression(); r.maybe(50) {
			// sidera also removes lines that are the same as line
			s, a["regexp"] = append(s, "match", e, "line", "no such line"), e
		} else {
			s, a["line"] = append(s, "line", line), line
		}
		return testCase{Before: "", Sidera: call("file.line", s...), Ansible: map[string]any{"lineinfile": a}}
	}
	s, a["line"] = append(s, "line", line), line
	if e := r.expression(); r.maybe(50) {
		s, a["regexp"] = append(s, "match", e), e
	}
	if r.maybe(20) {
		s, a["create"] = append(s, "create", true), true
	}
	return testCase{Sidera: call("file.line", r.where(s, a, a["regexp"] == nil)...), Ansible: map[string]any{"lineinfile": a}}
}

func (r maker) fileBlock() testCase {
	block := strings.Join(r.lines(), "\n")
	s, a := []any{"path", path, "marker", "# {mark} x", "block", block}, map[string]any{"path": path, "marker": "# {mark} x", "block": block}
	return testCase{Sidera: call("file.block", r.where(s, a, false)...), Ansible: map[string]any{"blockinfile": a}}
}

func (r maker) fileReplace() testCase {
	e, to := r.expression(), r.one("", "X", "Y Z", "É", "X\nY")
	for regexp.MustCompile("(?m)" + e).MatchString(to) { // sidera refuses it
		e = r.expression()
	}
	return testCase{
		Sidera:  call("file.replace", "path", path, "regex", e, "repl", to),
		Ansible: map[string]any{"replace": map[string]any{"path": path, "regexp": e, "replace": to}},
	}
}

func (r maker) fileAttrs() testCase {
	s, a := []any{"path", path}, map[string]any{"path": path}
	mode := fmt.Sprintf("%04o", r.IntN(0o10000))
	s, a["mode"] = append(s, "mode", mode), mode
	for _, who := range []string{"owner", "group"} {
		if v := r.one("deploy", "4321", ""); v != "" {
			s, a[who] = append(s, who, v), v
		}
	}
	return testCase{Before: r.one(": >f", "mkdir f") + "; chmod " + fmt.Sprintf("%04o", r.IntN(0o10000)) + " f; chown " + r.one("0:0", "deploy:0", "4321:4321") + " f", Sidera: call("file.attrs", s...), Ansible: map[string]any{"file": a}}
}

// TestRandom runs cases at random, for FOR on each system (default 1m for each
// of the four operations). SEED has it run those of an earlier time.
func TestRandom(t *testing.T) {
	limit := 4 * time.Minute
	if s := os.Getenv("FOR"); s != "" {
		var err error
		if limit, err = time.ParseDuration(s); err != nil {
			t.Fatal(err)
		}
	}
	seed := uint64(time.Now().UnixNano()) //nolint:gosec // any number will do
	if s := os.Getenv("SEED"); s != "" {
		var err error
		if seed, err = strconv.ParseUint(s, 10, 64); err != nil {
			t.Fatal(err)
		}
	}
	end := time.Now().Add(limit)
	dir := t.TempDir()
	makeKey(t, dir)
	must(t, "build", "-q", "-t", "sidera-compare-ansible", "ansible")
	for _, system := range systems {
		if s := os.Getenv("SYSTEM"); s != "" && s != system {
			continue
		}
		t.Run(system, func(t *testing.T) {
			t.Parallel()
			image := "sidera-compare-" + system
			must(t, "build", "-q", "-t", image, "-f", "targets/"+system+".Dockerfile", dir+"/key")
			net := newNetwork(t, image)
			n := 0
			for s := seed; time.Now().Before(end); s++ {
				t.Logf("SEED=%d", s)
				var cases []*testCase
				for i := range batch {
					r := maker{rand.New(rand.NewPCG(s, uint64(i)))} //nolint:gosec // it is a test
					c := []func() testCase{r.fileLine, r.fileBlock, r.fileReplace, r.fileAttrs}[i%4]()
					if c.Before == "" {
						ls := r.lines()
						if i%4 == 1 && r.maybe(40) { // a block is there already
							ls = append(append(ls, "# BEGIN x", r.line(), "# END x"), r.lines()...)
						}
						c.Before = r.file(ls)
					}
					c.id, c.state = fmt.Sprintf("seed-%d-%d", s, i), []string{"files"}
					cases = append(cases, &c)
				}
				n += len(cases)
				runBatch(t, system, image, dir, net, cases)
			}
			t.Logf("%d cases", n)
		})
	}
}

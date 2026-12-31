// Package compare runs the same cases through sidera and through Ansible and
// compares what they do to a host: "make compare" does so, with docker. Ansible
// is a program in a container of its own, and nobody who writes cases reads its
// source, its tests or the examples of its documentation (AGENTS.md).
package compare

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// group is a file of cases/: cases of one operation.
type group struct {
	name  string
	State []string // the parts of state.sh to look at; empty: files
	Init  bool     // the host needs its init system
	On    []string // the systems; empty: all
	Cases []testCase
}

// testCase is the same thing done by both.
type testCase struct {
	Name    string
	Before  string         // a script that makes the host ready
	Sidera  string         // a call, to which the harness adds _become
	Ansible map[string]any // a task
	On      []string       // the systems; empty: those of the group
	// Value compares what they report: an expression of Starlark and one of
	// Jinja, over the result r of each.
	Value *struct{ Sidera, Ansible string }

	id      string // the group and the name
	state   []string
	init    bool
	differs []difference
}

// chapter is a part of differs.yaml, which docs_test.go reads too.
type chapter struct {
	Title               string
	Operations, Modules []string
	Differences         []difference
}

// difference is one that is meant, or open: nobody has decided about it yet.
type difference struct {
	Why   string // for people who come from Ansible
	Open  bool
	On    []string            // the systems; empty: all
	Cases map[string][]string // for a case, the kinds as differences returns them
}

// outcome is what a program says that it did.
type outcome struct {
	OK      bool   `json:"ok"`
	Changed bool   `json:"changed"`
	Message string `json:"msg"`
	Value   string `json:"value"`
}

// observed is what one of the programs did: a simulation, a run and another
// one, and the state of the host before and after each.
type observed struct {
	outcomes [3]outcome
	states   [4]string
}

// unlike says whether two outcomes differ. What fails has no say in whether it
// changed something: the state tells.
func unlike(a, b outcome) bool { return a.OK != b.OK || a.OK && a.Changed != b.Changed }

// The kinds of differences, in the order of the runs.
var kinds = []string{
	"simulation", // it predicts another thing
	"touched",    // the simulation changes the host
	"failure",    // one fails
	"changed",    // one says that it changed something
	"state",      // the host is another one after it
	"value",      // it reports another thing
	"again",      // the second run changes something, by its word or by the state
}

// differences finds the kinds in which two programs differ, each with a text
// that shows it.
func differences(s, a observed) map[string]string {
	out := map[string]string{}
	says := func(o outcome) string {
		if !o.OK {
			return "fails: " + o.Message
		}
		return fmt.Sprintf("changed: %v", o.Changed)
	}
	both := func(kind string, differ bool, s, a string) {
		if differ {
			out[kind] = "sidera " + s + "\nansible " + a
		}
	}
	o, p := s.outcomes, a.outcomes
	both("simulation", unlike(o[0], p[0]), says(o[0]), says(p[0]))
	for who, x := range map[string]observed{"sidera": s, "ansible": a} {
		if x.states[0] != x.states[1] {
			out["touched"] += who + ":\n" + lineDiff(x.states[0], x.states[1])
		}
	}
	both("failure", o[1].OK != p[1].OK, says(o[1]), says(p[1]))
	both("changed", o[1].OK && p[1].OK && o[1].Changed != p[1].Changed, says(o[1]), says(p[1]))
	if s.states[2] != a.states[2] {
		out["state"] = "- sidera, + ansible\n" + lineDiff(s.states[2], a.states[2])
	}
	both("value", o[1].Value != p[1].Value, o[1].Value, p[1].Value)
	sMoves, aMoves := s.states[2] != s.states[3], a.states[2] != a.states[3]
	both("again", unlike(o[2], p[2]) || sMoves != aMoves,
		fmt.Sprintf("%s, state changes: %v", says(o[2]), sMoves), fmt.Sprintf("%s, state changes: %v", says(p[2]), aMoves))
	return out
}

// verdict is what is wrong with a case on a system: differences that are not
// written down, and those written down that are not there.
func verdict(c *testCase, system string, found map[string]string) []string {
	var wrong []string
	meant := map[string]bool{}
	for _, d := range c.differs {
		if len(d.On) == 0 || slices.Contains(d.On, system) {
			for _, w := range d.Cases[c.id] {
				meant[w] = true
			}
		}
	}
	for _, k := range kinds {
		switch text, ok := found[k]; {
		case ok && !meant[k]:
			wrong = append(wrong, k+": "+text)
		case !ok && meant[k]:
			wrong = append(wrong, k+": written down as a difference, but both do the same")
		}
	}
	return wrong
}

// lineDiff has the lines that are in one of two texts only.
func lineDiff(a, b string) string {
	var out strings.Builder
	as, bs := strings.Split(a, "\n"), strings.Split(b, "\n")
	only := func(sign string, xs, ys []string) {
		left := map[string]int{}
		for _, y := range ys {
			left[y]++
		}
		for _, x := range xs {
			if left[x]--; left[x] < 0 {
				out.WriteString(sign + x + "\n")
			}
		}
	}
	only("-", as, bs)
	only("+", bs, as)
	if out.Len() == 0 {
		return "(the same lines in another order)\n"
	}
	return out.String()
}

var goodName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// decode reads a file of YAML, and refuses fields that v has not.
func decode(file string, v any) error {
	b, err := os.ReadFile(file) //nolint:gosec // the cases
	if err != nil {
		return err
	}
	d := yaml.NewDecoder(bytes.NewReader(b))
	d.KnownFields(true)
	if err := d.Decode(v); err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	return nil
}

// readCases reads all groups and the differences, and checks them.
func readCases() ([]*testCase, error) {
	files, err := filepath.Glob("cases/*.yaml")
	if err != nil {
		return nil, err
	}
	var out []*testCase
	for _, f := range files {
		g := group{name: strings.TrimSuffix(filepath.Base(f), ".yaml")}
		if err := decode(f, &g); err != nil {
			return nil, err
		}
		seen := map[string]bool{}
		for i := range g.Cases {
			c := &g.Cases[i]
			c.id, c.state, c.init = g.name+"/"+c.Name, g.State, g.Init
			if len(c.state) == 0 {
				c.state = []string{"files"}
			}
			if len(c.On) == 0 {
				c.On = g.On
			}
			if !goodName.MatchString(c.Name) || seen[c.Name] || !strings.HasSuffix(strings.TrimSpace(c.Sidera), ")") || len(c.Ansible) == 0 {
				return nil, fmt.Errorf("%s: case %d (%s): it needs a name of its own, a call of sidera and a task of Ansible", f, i+1, c.Name)
			}
			seen[c.Name] = true
			out = append(out, c)
		}
	}
	var chapters []chapter
	if err := decode("differs.yaml", &chapters); err != nil {
		return nil, err
	}
	for _, ch := range chapters {
		for _, d := range ch.Differences {
			if d.Why == "" || len(d.Cases) == 0 {
				return nil, fmt.Errorf("differs.yaml: %s: a difference needs why and cases", ch.Title)
			}
			for id, what := range d.Cases {
				i := slices.IndexFunc(out, func(c *testCase) bool { return c.id == id })
				if i < 0 || len(what) == 0 || slices.ContainsFunc(what, func(w string) bool { return !slices.Contains(kinds, w) }) {
					return nil, fmt.Errorf("differs.yaml: %s: want a case, and kinds out of %s", id, strings.Join(kinds, ", "))
				}
				out[i].differs = append(out[i].differs, d)
			}
		}
	}
	return out, nil
}

func TestCases(t *testing.T) {
	cases, err := readCases()
	if err != nil || len(cases) == 0 {
		t.Fatalf("%d cases, %v", len(cases), err)
	}
}

// Each kind of difference is found, and only that one.
func TestDifferences(t *testing.T) {
	same := func() observed {
		yes := outcome{OK: true, Changed: true, Value: "v"}
		return observed{outcomes: [3]outcome{yes, yes, {OK: true, Value: "v"}}, states: [4]string{"a", "a", "a\nb", "a\nb"}}
	}
	if d := differences(same(), same()); len(d) != 0 {
		t.Errorf("the same: %v", d)
	}
	for _, c := range []struct {
		kind  string
		plant func(*observed)
	}{
		{"simulation", func(o *observed) { o.outcomes[0].Changed = false }},
		{"simulation", func(o *observed) { o.outcomes[0].OK = false }},
		{"touched", func(o *observed) { o.states[1] = "z" }},
		{"failure", func(o *observed) { o.outcomes[1].OK = false }},
		{"changed", func(o *observed) { o.outcomes[1].Changed = false }},
		{"state", func(o *observed) { o.states[2], o.states[3] = "a\nc", "a\nc" }},
		{"value", func(o *observed) { o.outcomes[1].Value = "w" }},
		{"again", func(o *observed) { o.outcomes[2].Changed = true }},
		{"again", func(o *observed) { o.states[3] = "c" }},
	} {
		for _, first := range []bool{true, false} {
			x, y := same(), same()
			c.plant(&x)
			d := differences(x, y)
			if !first {
				d = differences(y, x)
			}
			if len(d) != 1 || d[c.kind] == "" {
				t.Errorf("%s: %v", c.kind, d)
			}
			meant := &testCase{id: "x/y", differs: []difference{{Cases: map[string][]string{"x/y": {c.kind}}, On: []string{"alpine"}}}}
			if w := verdict(meant, "alpine", d); len(w) != 0 {
				t.Errorf("%s is meant: %v", c.kind, w)
			}
			if w := verdict(meant, "debian", d); len(w) != 1 {
				t.Errorf("%s is meant elsewhere: %v", c.kind, w)
			}
			if w := verdict(meant, "alpine", nil); len(w) != 1 {
				t.Errorf("%s is no longer there: %v", c.kind, w)
			}
		}
	}
}

package operation

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

// run executes a command in an empty project and returns what it prints.
func run(t *testing.T, c interface{ Execute([]string) error }) string {
	t.Helper()
	t.Chdir(t.TempDir())
	if err := os.WriteFile("sidera.yaml", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	old := Stdout
	Stdout = &b
	defer func() { Stdout = old }()
	if err := c.Execute(nil); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// The list has one line for each operation, whatever its documentation has.
func TestList(t *testing.T) {
	out := run(t, &List{})
	for l := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		if n := len(strings.Fields(l)); n < 5 || strings.Contains(l, "Fails:") {
			t.Errorf("line %q", l)
		}
	}
	if !strings.Contains(out, "Runs a shell script if another one says it is needed.\n") {
		t.Errorf("no summary of cmd.ensure in\n%s", out)
	}
}

func TestShow(t *testing.T) {
	c := &Show{}
	c.Args.Name = "cmd.ensure"
	out := run(t, c)
	at := -1
	for _, want := range []string{
		"cmd.ensure (target, plugin std)\nRuns a shell script if another one says it is needed.\n",
		"\n\nFirst runs the check:", "\n\nArguments:\n", "\nFails:\nWith invalid_argument", "\nExample:\n  cmd.ensure(h, ",
	} {
		i := strings.Index(out, want)
		if i <= at {
			t.Errorf("%q is missing or out of order in\n%s", want, out)
		}
		at = i
	}
	for l := range strings.SplitSeq(out[:strings.Index(out, "Arguments:")], "\n") {
		if len(l) > width {
			t.Errorf("line of %d characters: %q", len(l), l)
		}
	}
}

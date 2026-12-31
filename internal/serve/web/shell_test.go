package web

import (
	"fmt"
	"strings"
	"testing"
)

func TestShell(t *testing.T) {
	got := ""
	for _, p := range shell(testFile("colours.sh")) {
		if p.Class != "" {
			got += fmt.Sprintf("%s %q\n", strings.TrimPrefix(p.Class, "tok-"), p.Text)
		}
	}
	if want := testFile("colours.txt"); got != want {
		t.Errorf("got\n%swant\n%s", got, want)
	}
	if other := shell("#!/usr/bin/python3\nif x: 'y'\n"); len(other) != 1 || other[0].Class != "" {
		t.Errorf("python: %q", other)
	}
}

// Whatever a script is, its text stays as it is.
func FuzzShell(f *testing.F) {
	for _, text := range []string{testFile("colours.sh"), "", "\"", "'", "\\", "$", "${", "$(", "`", "<<", "<<E", "a <<E\n", "<<E\nE", ")", "\"$(\"", "${a\n}", "case in )", "<<''\n"} {
		f.Add(text)
	}
	f.Fuzz(func(t *testing.T, text string) {
		var all strings.Builder
		for _, p := range shell(text) {
			all.WriteString(p.Text)
		}
		if all.String() != text {
			t.Errorf("%q became %q", text, all.String())
		}
	})
}

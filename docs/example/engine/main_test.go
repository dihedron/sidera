package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("testdata")); err != nil {
		t.Fatal(err)
	}
	course, greeting := filepath.Join(dir, "main.star"), filepath.Join(dir, "greeting.txt")
	if err := run(t.Context(), &bytes.Buffer{}, false, []string{course}); err == nil || !strings.Contains(err.Error(), "asks for who: whom to greet") {
		t.Errorf("without a parameter: %v", err)
	}
	for _, apply := range []bool{false, true} {
		var out bytes.Buffer
		if err := run(t.Context(), &out, apply, []string{course, "who=you"}); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), "local.write") || !strings.Contains(out.String(), "1 changed") {
			t.Errorf("apply %v: %s", apply, out.String())
		}
		if b, _ := os.ReadFile(greeting); (string(b) == "hello you\n") != apply {
			t.Errorf("apply %v: the file has %q", apply, b)
		}
	}
}

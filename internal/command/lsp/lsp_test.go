package lsp

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/dihedron/sidera/internal/exitcode"
)

func TestExecute(t *testing.T) {
	in, out, log := Stdin, Stdout, Stderr
	t.Cleanup(func() { Stdin, Stdout, Stderr = in, out, log })
	var b bytes.Buffer
	Stdout, Stderr = &b, io.Discard
	var said strings.Builder
	for _, m := range []string{`{"id":1,"method":"initialize","params":{}}`, `{"id":2,"method":"shutdown"}`, `{"method":"exit"}`} {
		fmt.Fprintf(&said, "Content-Length: %d\r\n\r\n%s", len(m), m)
	}
	Stdin = strings.NewReader(said.String())
	if err := (&LSP{}).Execute(nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), `"name":"sidera"`) {
		t.Errorf("%s", &b)
	}
	if err := (&LSP{}).Execute([]string{"x"}); exitcode.Of(err) != exitcode.Usage {
		t.Errorf("an argument: %v", err)
	}
}

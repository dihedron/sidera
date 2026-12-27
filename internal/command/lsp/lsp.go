// Package lsp is the process command "sidera lsp": the language server
// (.specs/sidera-language-server.md §4).
package lsp

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/dihedron/sidera/internal/exitcode"
	"github.com/dihedron/sidera/internal/lsp"
	"github.com/dihedron/sidera/pkg/metadata"
)

// Stdin, Stdout and Stderr are what the command speaks on; tests replace them.
var (
	Stdin  io.Reader = os.Stdin
	Stdout io.Writer = os.Stdout
	Stderr io.Writer = os.Stderr
)

// LSP starts the language server.
type LSP struct {
	Stdio bool `long:"stdio" description:"Speak on the standard input and output: the only way there is, for the editors that say it"`
}

// Execute serves one editor until it says exit, or until SIGINT or SIGTERM.
func (c *LSP) Execute(args []string) error {
	if len(args) > 0 {
		return exitcode.With(exitcode.Usage, errors.New("unexpected argument "+args[0]))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return lsp.Serve(ctx, Stdin, Stdout, lsp.Options{
		Version: metadata.Version,
		Log:     slog.New(slog.NewTextHandler(Stderr, nil)),
	})
}

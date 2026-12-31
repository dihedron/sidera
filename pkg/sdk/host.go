package sdk

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

// chunk is the size of the pieces files travel in.
const chunk = 64 << 10

// Host is the target of one call. Its methods run on the host through the
// engine, as the user the call asks for (_become); they fail once the call
// is over.
type Host struct {
	Name   string
	handle string
	exec   pluginv1.ExecutorClient
}

// Script is a scriptlet: POSIX sh unless Interpreter says otherwise.
type Script struct {
	Name        string // for events
	Text        string
	Args        []string
	Interpreter string // sh, bash, or raw: Text is a command line for the login shell
	Stdin       []byte
	Env         map[string]string // visible to the user it runs as, and to root
}

// Output is what a scriptlet left behind.
type Output struct {
	ExitCode       int
	Stdout, Stderr []byte
	Truncated      bool // Stdout or Stderr was cut at the engine's cap
	Records        []Record
}

// Record is a result record of a scriptlet (spec §10).
type Record struct {
	Type, Key string
	Value     []byte
}

// Get is what sr_emit out KEY reported; empty if nothing did.
func (o *Output) Get(key string) string {
	for _, r := range o.Records {
		if r.Type == "out" && r.Key == key {
			return string(r.Value)
		}
	}
	return ""
}

// Changed says whether sr_changed reported a change.
func (o *Output) Changed() bool {
	for _, r := range o.Records {
		if r.Type == "changed" && string(r.Value) == "true" {
			return true
		}
	}
	return false
}

// Diff is what sr_diff reported, one line each.
func (o *Output) Diff() string {
	var b strings.Builder
	for _, r := range o.Records {
		if r.Type == "diff" {
			b.Write(r.Value)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// Err is the failure of a scriptlet: what sr_fail said, with its kind, or an
// exit code other than 0, with the end of the standard error.
func (o *Output) Err() error {
	said := Tail(strings.TrimSpace(string(o.Stderr)), 500)
	if said != "" {
		said = ": " + said
	}
	for _, r := range o.Records {
		if r.Type == "fail" {
			return Errorf(r.Key, "%s%s", r.Value, said)
		}
	}
	if o.ExitCode != 0 {
		return Errorf("exit_code", "exit code %d%s", o.ExitCode, said)
	}
	return nil
}

// Tail keeps at most the last n bytes of s, where a command says why it
// failed.
func Tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[len(s)-n:]
	for s != "" && !utf8.RuneStart(s[0]) {
		s = s[1:]
	}
	return "..." + s
}

// Exec runs a scriptlet. An exit code other than 0 is not an error: see
// Output.Err.
func (h Host) Exec(ctx context.Context, s Script) (*Output, error) { return h.run(ctx, s, false) }

// AtEnd leaves a scriptlet for the end of the run, whether it succeeds or
// not: it removes what must not stay on the host. A failure is a warning.
// A run that is cut short there and resumed runs it again.
func (h Host) AtEnd(ctx context.Context, s Script) error {
	_, err := h.run(ctx, s, true)
	return err
}

// run has the engine run a script on the host. atEnd marks one that is to run
// when the run ends: it is only noted now, and has no output.
func (h Host) run(ctx context.Context, s Script, atEnd bool) (*Output, error) {
	r, err := h.exec.Exec(ctx, &pluginv1.ExecRequest{
		Handle: h.handle, Name: s.Name, Script: s.Text, Args: s.Args,
		Interpreter: s.Interpreter, Stdin: s.Stdin, Env: s.Env, AtEnd: atEnd,
	})
	if err != nil {
		// the engine's timer may fire a moment before that of ctx: whoever asks
		// ctx next must hear that the time is over
		if d, ok := ctx.Deadline(); ok && status.Code(err) == codes.DeadlineExceeded && time.Until(d) < time.Second {
			<-ctx.Done()
		}
		return nil, FromStatus(err)
	}
	out := &Output{ExitCode: int(r.GetExitCode()), Stdout: r.GetStdout(), Stderr: r.GetStderr(), Truncated: r.GetTruncated()}
	for _, rec := range r.GetRecords() {
		out.Records = append(out.Records, Record{Type: rec.GetType(), Key: rec.GetKey(), Value: rec.GetValue()})
	}
	return out, nil
}

// Put writes a file atomically, with the permission bits mode; owner is
// user[:group], empty to leave it.
func (h Host) Put(ctx context.Context, path string, mode uint32, owner string, r io.Reader) error {
	ctx, cancel := context.WithCancel(ctx) // an early return must not leave a half-sent file waiting
	defer cancel()
	st, err := h.exec.Put(ctx)
	if err != nil {
		return FromStatus(err)
	}
	err = st.Send(&pluginv1.PutRequest{Part: &pluginv1.PutRequest_Header{Header: &pluginv1.PutHeader{Handle: h.handle, Path: path, Mode: mode, Owner: owner}}})
	buf := make([]byte, chunk)
	for err == nil {
		n, rerr := r.Read(buf)
		if n > 0 {
			err = st.Send(&pluginv1.PutRequest{Part: &pluginv1.PutRequest_Chunk{Chunk: buf[:n]}})
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return fmt.Errorf("put %s: %w", path, rerr)
		}
	}
	// on a send error, the reason is in the answer
	_, err = st.CloseAndRecv()
	return FromStatus(err)
}

// Get reads a file of at most limit bytes.
func (h Host) Get(ctx context.Context, path string, limit int) ([]byte, error) {
	ctx, cancel := context.WithCancel(ctx) // stops the transfer on early return
	defer cancel()
	st, err := h.exec.Get(ctx, &pluginv1.GetRequest{Handle: h.handle, Path: path})
	if err != nil {
		return nil, FromStatus(err)
	}
	var b bytes.Buffer
	for {
		m, err := st.Recv()
		if errors.Is(err, io.EOF) {
			return b.Bytes(), nil
		}
		if err != nil {
			return nil, FromStatus(err)
		}
		if b.Len()+len(m.GetChunk()) > limit {
			return nil, fmt.Errorf("get %s: larger than %d bytes", path, limit)
		}
		b.Write(m.GetChunk())
	}
}

// Features returns the path of each of the tools names that the host has.
func (h Host) Features(ctx context.Context, names ...string) (map[string]string, error) {
	r, err := h.exec.Features(ctx, &pluginv1.FeaturesRequest{Handle: h.handle, Names: names})
	if err != nil {
		return nil, FromStatus(err)
	}
	return r.GetFeatures(), nil
}

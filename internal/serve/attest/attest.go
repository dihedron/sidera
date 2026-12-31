// Package attest tells a SPIRE agent which run of "sidera serve" a process is
// (.specs/sidera-identity.md §3). The agent starts sidera as a workload
// attestor (Main), which asks the worker on this machine through a socket: the
// worker started the process, so it knows.
//
// One connection carries one question and one answer, each a line of JSON.
package attest

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"time"
)

const (
	// timeout is how long a question and its answer may take. The worker
	// answers from memory.
	timeout = 5 * time.Second
	// longest is the size of a line: a person may be in hundreds of groups.
	longest = 1 << 20
	// asking is how many may ask at once. A run asks a few times.
	asking = 64
)

// question names a process of this machine.
type question struct {
	PID int `json:"pid"`
}

// answer has the selectors of the run that the process is, without the type
// "sidera:" that SPIRE puts in front; none for a process that is no run.
type answer struct {
	Selectors []string `json:"selectors"`
	Error     string   `json:"error,omitempty"`
}

// Ask asks the worker at socket which run the process pid is. The answer is
// empty for one that is none. It refuses a socket in a directory that other
// users can write to, as they could put their own in its place.
func Ask(ctx context.Context, socket string, pid int) ([]string, error) {
	if err := guarded(socket); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, fmt.Errorf("the worker of sidera serve: %w", err)
	}
	defer func() { _ = c.Close() }()
	if t, ok := ctx.Deadline(); ok {
		if err := c.SetDeadline(t); err != nil {
			return nil, err
		}
	}
	var a answer
	// a worker that refuses hangs up without reading: its answer says why
	sent := json.NewEncoder(c).Encode(question{PID: pid})
	if err = read(c, &a); err != nil {
		err = errors.Join(sent, err)
	}
	switch {
	case err != nil:
		return nil, fmt.Errorf("the worker of sidera serve at %s: %w", socket, err)
	case a.Error != "":
		return nil, fmt.Errorf("the worker of sidera serve at %s: %s", socket, a.Error)
	}
	return a.Selectors, nil
}

// read reads one line of JSON into v.
func read(r io.Reader, v any) error {
	line, err := bufio.NewReader(io.LimitReader(r, longest)).ReadBytes('\n')
	if errors.Is(err, io.EOF) {
		return errors.New("the message is cut short, or too long")
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(line, v)
}

// guarded refuses a socket whose directory others than its owner can write to.
func guarded(socket string) error {
	dir := filepath.Dir(socket)
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s: others than its owner can write to it, and could answer in place of the worker: chmod go-w", dir)
	}
	return nil
}

// Listen makes the socket of a worker. It takes the place of one that a
// worker left behind, but not of one that still answers, nor of any other
// file.
func Listen(socket string) (net.Listener, error) {
	if err := guarded(socket); err != nil {
		return nil, err
	}
	info, err := os.Lstat(socket)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	case info.Mode().Type() != fs.ModeSocket:
		return nil, fmt.Errorf("%s is there, and is no socket", socket)
	default:
		if c, err := net.DialTimeout("unix", socket, timeout); err == nil {
			_ = c.Close()
			return nil, fmt.Errorf("%s: another worker answers there", socket)
		}
		if err := os.Remove(socket); err != nil {
			return nil, err
		}
	}
	l, err := net.Listen("unix", socket)
	if err != nil {
		return nil, err
	}
	// who may ask is checked for each connection: this keeps others from trying
	if err := os.Chmod(socket, 0o600); err != nil {
		return nil, errors.Join(err, l.Close())
	}
	return l, nil
}

// Server answers the attestor.
type Server struct {
	// Of gives the selectors of the run that a process is; none if it is no
	// run.
	Of  func(pid int) []string
	Log *slog.Logger
	// User is the ID of the one user who may ask: root, but for tests.
	User int
}

// Serve answers until l is closed.
func (s *Server) Serve(l net.Listener) {
	slots := make(chan struct{}, asking)
	for {
		c, err := l.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil { // such as too many open files
			s.Log.Error("a question of the SPIRE agent is not heard", "error", err)
			time.Sleep(100 * time.Millisecond)
			continue
		}
		slots <- struct{}{}
		go func() {
			defer func() { <-slots }()
			if err := s.answer(c); err != nil {
				s.Log.Error("the SPIRE agent has no answer", "error", err)
			}
		}()
	}
}

// answer answers one question, if root asks it.
func (s *Server) answer(c net.Conn) error {
	defer func() { _ = c.Close() }()
	if err := c.SetDeadline(time.Now().Add(timeout)); err != nil {
		return err
	}
	uid, err := peer(c)
	if err != nil {
		return err
	}
	if uid != s.User {
		return errors.Join(fmt.Errorf("user ID %d asked, and only root may", uid), json.NewEncoder(c).Encode(answer{Error: "only root may ask"}))
	}
	var q question
	if err := read(c, &q); err != nil {
		return err
	}
	return json.NewEncoder(c).Encode(answer{Selectors: s.Of(q.PID)})
}

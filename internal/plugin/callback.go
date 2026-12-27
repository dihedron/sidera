package plugin

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/dihedron/sidera/internal/event"
	"github.com/dihedron/sidera/internal/fleet"
	"github.com/dihedron/sidera/internal/lang"
	"github.com/dihedron/sidera/internal/remote"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

// Transport acts on hosts for the plugins; remote.Pool is the one over SSH. become is the user to act as, empty for the login user.
// Every method returns once ctx ends.
type Transport interface {
	Exec(ctx context.Context, h *fleet.Host, become string, r *pluginv1.ExecRequest) (*pluginv1.ExecResponse, error)
	Put(ctx context.Context, h *fleet.Host, become string, f *pluginv1.PutHeader, data io.Reader) error
	Get(ctx context.Context, h *fleet.Host, become, path string, w io.Writer) error
	Features(ctx context.Context, h *fleet.Host, names []string) (map[string]string, error)
}

// noTransport is the Transport of commands that reach no host.
type noTransport struct{}

var errNoTransport = &lang.OpError{Kind: "unreachable", Message: "hosts cannot be reached here"}

func (noTransport) Exec(context.Context, *fleet.Host, string, *pluginv1.ExecRequest) (*pluginv1.ExecResponse, error) {
	return nil, errNoTransport
}

func (noTransport) Put(context.Context, *fleet.Host, string, *pluginv1.PutHeader, io.Reader) error {
	return errNoTransport
}

func (noTransport) Get(context.Context, *fleet.Host, string, string, io.Writer) error {
	return errNoTransport
}

func (noTransport) Features(context.Context, *fleet.Host, []string) (map[string]string, error) {
	return nil, errNoTransport
}

// grant is what a handle allows: one host, for the duration of one call.
type grant struct {
	scope lang.Scope
	ctx   context.Context // ends with the call
	busy  sync.WaitGroup  // requests being served
}

// callbacks serves Executor and Events to one plugin. Each plugin has its
// own, so a handle is worth nothing in another plugin's hands.
type callbacks struct {
	pluginv1.UnimplementedExecutorServer
	pluginv1.UnimplementedEventsServer
	plugin    string
	transport Transport
	events    lang.Events

	mu     sync.Mutex
	grants map[string]*grant
	atEnd  []deferred
}

// deferred is a scriptlet for the end of the run.
type deferred struct {
	scope lang.Scope
	req   *pluginv1.ExecRequest
	given bool // to the caller of the call that left it
}

// deferred returns what the calls of a task left since it was last asked.
func (c *callbacks) deferred(taskID string) ([][]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out [][]byte
	for i := range c.atEnd {
		d := &c.atEnd[i]
		if d.given || d.scope.TaskID != taskID {
			continue
		}
		b, err := proto.Marshal(d.req)
		if err != nil {
			return nil, fmt.Errorf("scriptlet for the end of the run: %w", err)
		}
		d.given = true
		out = append(out, b)
	}
	return out, nil
}

// again leaves scriptlets of an earlier part of the run.
func (c *callbacks) again(s lang.Scope, scriptlets [][]byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, b := range scriptlets {
		r := &pluginv1.ExecRequest{}
		if err := proto.Unmarshal(b, r); err != nil {
			return fmt.Errorf("scriptlet for the end of the run: %w", err)
		}
		c.atEnd = append(c.atEnd, deferred{scope: s, req: r, given: true})
	}
	return nil
}

// maxAtEnd bounds them, per plugin.
const maxAtEnd = 10000

// grant opens a handle for a call; revoke ends it, stops the requests it
// still has and waits for them: nothing of a call outlives it.
func (c *callbacks) grant(ctx context.Context, s lang.Scope) (handle string, revoke func()) {
	handle = rand.Text()
	ctx, cancel := context.WithCancel(ctx)
	g := &grant{scope: s, ctx: ctx}
	c.mu.Lock()
	c.grants[handle] = g
	c.mu.Unlock()
	return handle, func() {
		c.mu.Lock()
		delete(c.grants, handle)
		c.mu.Unlock()
		cancel()
		g.busy.Wait()
	}
}

// enter starts serving a request under a handle: the context ends with the
// request or with the call, whichever is first.
func (c *callbacks) enter(ctx context.Context, handle string) (context.Context, *grant, func(), error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	g := c.grants[handle]
	if g == nil {
		return nil, nil, nil, status.Error(codes.PermissionDenied, "invalid handle: a handle is valid during its call only")
	}
	g.busy.Add(1)
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(g.ctx, cancel)
	return ctx, g, func() { stop(); cancel(); g.busy.Done() }, nil
}

func (c *callbacks) enterHost(ctx context.Context, handle string) (context.Context, *grant, func(), error) {
	ctx, g, leave, err := c.enter(ctx, handle)
	if err == nil && g.scope.Host == nil {
		leave()
		return nil, nil, nil, status.Errorf(codes.PermissionDenied, "%s has no host", g.scope.Op)
	}
	return ctx, g, leave, err
}

// failure carries the kind of an error to the plugin, whose SDK takes it
// back out.
func failure(err error) error {
	if err == nil {
		return nil
	}
	e := &pluginv1.Error{Message: err.Error()}
	var oe *lang.OpError
	if errors.As(err, &oe) {
		e.Kind = oe.Kind
	}
	s, derr := status.New(codes.Unknown, e.Message).WithDetails(e)
	if derr != nil {
		return status.Error(codes.Unknown, e.Message)
	}
	return s.Err()
}

func (c *callbacks) emit(g *grant, typ event.Type, attrs map[string]any) error {
	if c.events == nil {
		return nil
	}
	attrs["plugin"], attrs["op"], attrs["host"] = c.plugin, g.scope.Op, "-"
	if g.scope.Host != nil {
		attrs["host"] = g.scope.Host.Name
	}
	return c.events.Emit(g.scope.TaskID, typ, attrs)
}

// execEvent emits the exec event of a request on the host.
func (c *callbacks) execEvent(g *grant, start time.Time, err error, attrs map[string]any) error {
	attrs["duration_ms"], attrs["become"] = time.Since(start).Milliseconds(), g.scope.Become
	if err != nil {
		attrs["error"] = err.Error()
	}
	return c.emit(g, event.Exec, attrs)
}

func (c *callbacks) Exec(ctx context.Context, r *pluginv1.ExecRequest) (*pluginv1.ExecResponse, error) {
	ctx, g, leave, err := c.enterHost(ctx, r.GetHandle())
	if err != nil {
		return nil, err
	}
	defer leave()
	if r.GetAtEnd() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if len(c.atEnd) >= maxAtEnd {
			return nil, failure(fmt.Errorf("more than %d scriptlets for the end of the run", maxAtEnd))
		}
		c.atEnd = append(c.atEnd, deferred{scope: g.scope, req: r})
		return &pluginv1.ExecResponse{}, nil
	}
	return c.exec(ctx, g, r)
}

// finish runs what was left for the end of the run, last first.
func (c *callbacks) finish(ctx context.Context) {
	c.mu.Lock()
	todo := c.atEnd
	c.atEnd = nil
	c.mu.Unlock()
	for _, d := range slices.Backward(todo) {
		g := &grant{scope: d.scope}
		resp, err := c.exec(ctx, g, d.req)
		if err == nil && resp.GetExitCode() != 0 {
			err = fmt.Errorf("exit code %d", resp.GetExitCode())
		}
		if err != nil {
			s, _ := status.FromError(err)
			_ = c.emit(g, event.Warn, map[string]any{"msg": "cleaning up failed: " + d.req.GetName(), "error": s.Message()})
		}
	}
}

func (c *callbacks) exec(ctx context.Context, g *grant, r *pluginv1.ExecRequest) (*pluginv1.ExecResponse, error) {
	start := time.Now()
	resp, err := c.transport.Exec(ctx, g.scope.Host, g.scope.Become, r)
	sum := sha256.Sum256([]byte(r.GetScript()))
	interpreter := r.GetInterpreter()
	if interpreter == "" {
		interpreter = "sh"
	}
	attrs := map[string]any{"script": r.GetName(), "script_sha256": hex.EncodeToString(sum[:]), "interpreter": interpreter, "srlib_sha256": remote.LibHash}
	if err == nil {
		attrs["exit_code"], attrs["truncated"] = resp.GetExitCode(), resp.GetTruncated()
		attrs["stdout"], attrs["stderr"] = string(resp.GetStdout()), string(resp.GetStderr())
	}
	if eerr := c.execEvent(g, start, err, attrs); eerr != nil {
		return nil, failure(eerr)
	}
	for _, rec := range resp.GetRecords() {
		var eerr error
		switch rec.GetType() {
		case "log":
			eerr = c.emit(g, event.Log, map[string]any{"level": "info", "msg": string(rec.GetValue())})
		case "warn":
			eerr = c.emit(g, event.Warn, map[string]any{"msg": string(rec.GetValue())})
		}
		if eerr != nil {
			return nil, failure(eerr)
		}
	}
	return resp, failure(err)
}

// chunks reads the data of a Put.
type chunks struct {
	st   pluginv1.Executor_PutServer
	rest []byte
}

func (r *chunks) Read(p []byte) (int, error) {
	for len(r.rest) == 0 {
		m, err := r.st.Recv()
		if err != nil {
			return 0, err // io.EOF at the end
		}
		if m.GetHeader() != nil {
			return 0, errors.New("a second header")
		}
		r.rest = m.GetChunk()
	}
	n := copy(p, r.rest)
	r.rest = r.rest[n:]
	return n, nil
}

func (c *callbacks) Put(st pluginv1.Executor_PutServer) error {
	first, err := st.Recv()
	if err != nil {
		return err
	}
	f := first.GetHeader()
	if f == nil || f.GetPath() == "" || f.GetMode() > 0o7777 {
		return status.Error(codes.InvalidArgument, "put: want a header first, with a path and permission bits")
	}
	ctx, g, leave, err := c.enterHost(st.Context(), f.GetHandle())
	if err != nil {
		return err
	}
	defer leave()
	start := time.Now()
	err = c.transport.Put(ctx, g.scope.Host, g.scope.Become, f, &chunks{st: st})
	if eerr := c.execEvent(g, start, err, map[string]any{"put": f.GetPath(), "mode": fmt.Sprintf("%04o", f.GetMode()), "owner": f.GetOwner()}); eerr != nil {
		return failure(eerr)
	}
	if err != nil {
		return failure(err)
	}
	return st.SendAndClose(&pluginv1.PutResponse{})
}

type sender struct{ st pluginv1.Executor_GetServer }

func (s sender) Write(p []byte) (int, error) {
	if err := s.st.Send(&pluginv1.GetResponse{Chunk: bytes.Clone(p)}); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (c *callbacks) Get(r *pluginv1.GetRequest, st pluginv1.Executor_GetServer) error {
	ctx, g, leave, err := c.enterHost(st.Context(), r.GetHandle())
	if err != nil {
		return err
	}
	defer leave()
	start := time.Now()
	err = c.transport.Get(ctx, g.scope.Host, g.scope.Become, r.GetPath(), sender{st})
	if eerr := c.execEvent(g, start, err, map[string]any{"get": r.GetPath()}); eerr != nil {
		return failure(eerr)
	}
	return failure(err)
}

func (c *callbacks) Features(ctx context.Context, r *pluginv1.FeaturesRequest) (*pluginv1.FeaturesResponse, error) {
	ctx, g, leave, err := c.enterHost(ctx, r.GetHandle())
	if err != nil {
		return nil, err
	}
	defer leave()
	f, err := c.transport.Features(ctx, g.scope.Host, r.GetNames())
	if err != nil {
		return nil, failure(err)
	}
	return &pluginv1.FeaturesResponse{Features: f}, nil
}

var levels = map[pluginv1.Level]string{
	pluginv1.Level_LEVEL_DEBUG:    "debug",
	pluginv1.Level_LEVEL_WARN:     "warn",
	pluginv1.Level_LEVEL_PROGRESS: "progress",
}

func (c *callbacks) Emit(ctx context.Context, r *pluginv1.EmitRequest) (*pluginv1.EmitResponse, error) {
	_, g, leave, err := c.enter(ctx, r.GetHandle())
	if err != nil {
		return nil, err
	}
	defer leave()
	level, typ := levels[r.GetLevel()], event.Log
	switch level {
	case "":
		level = "info"
	case "warn":
		typ = event.Warn
	}
	attrs := map[string]any{"level": level, "msg": r.GetMessage()}
	if len(r.GetFields()) > 0 {
		attrs["fields"] = maps.Clone(r.GetFields())
	}
	if err := c.emit(g, typ, attrs); err != nil {
		return nil, failure(err)
	}
	return &pluginv1.EmitResponse{}, nil
}

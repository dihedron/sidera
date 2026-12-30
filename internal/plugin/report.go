package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/dihedron/sidera/internal/event"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

// maxRequests is how many requests of one call are recorded.
const maxRequests = 500

// maxLine bounds the title and the result of a request.
const maxLine = 1 << 10

// asked is what a call has reported so far.
type asked struct {
	mu       sync.Mutex
	last     string // the last request with its answer, to know when it comes again
	title    string
	repeated int // how often it came again
	count    int
	more     int // those past maxRequests
}

// Report adds a request that an operation made to the events of the run, without
// its secrets. One that repeats the one before, and has the same answer, is only
// counted: an operation that waits asks the same many times. A type that this
// sidera does not know is shown by its title and its result, so that a plugin may
// be newer than sidera.
func (c *callbacks) Report(ctx context.Context, r *pluginv1.ReportRequest) (*pluginv1.ReportResponse, error) {
	_, g, leave, err := c.enter(ctx, r.GetHandle())
	if err != nil {
		return nil, err
	}
	defer leave()
	attrs, same, err := c.request(r)
	if err != nil {
		return nil, err
	}
	a := &g.asked
	a.mu.Lock()
	defer a.mu.Unlock()
	if same == a.last {
		a.repeated++
		return &pluginv1.ReportResponse{}, nil
	}
	if a.count == maxRequests {
		a.more++
		return &pluginv1.ReportResponse{}, nil
	}
	if err := c.repeats(g); err != nil {
		return nil, failure(err)
	}
	a.last, a.title = same, fmt.Sprint(attrs["title"])
	a.count++
	if err := c.emit(g, event.Request, attrs); err != nil {
		return nil, failure(err)
	}
	return &pluginv1.ReportResponse{}, nil
}

// repeats says how often the last request came again, if it did. The caller has
// the lock.
func (c *callbacks) repeats(g *grant) error {
	n := g.asked.repeated
	if n == 0 {
		return nil
	}
	g.asked.repeated = 0
	return c.emit(g, event.Request, map[string]any{"type": "text", "title": g.asked.title, "repeated": n})
}

// settle ends the requests of a call: what was only counted becomes an event.
func (c *callbacks) settle(g *grant) {
	g.asked.mu.Lock()
	defer g.asked.mu.Unlock()
	_ = c.repeats(g) // only a bus that is closed fails, and it has no reader
	if n := g.asked.more; n > 0 {
		_ = c.emit(g, event.Request, map[string]any{"type": "text", "title": fmt.Sprintf("%d more requests, which are not recorded", n)})
	}
}

// request makes the fields of the event, and what tells a request with its answer
// from another one: no header, as many have the time or a number of the request.
func (c *callbacks) request(r *pluginv1.ReportRequest) (attrs map[string]any, same string, err error) {
	bad := func(format string, args ...any) (map[string]any, string, error) {
		return nil, "", status.Errorf(codes.InvalidArgument, "report: "+format, args...)
	}
	if r.GetType() == pluginv1.RequestType_REQUEST_TYPE_UNSPECIFIED || r.GetTitle() == "" {
		return bad("want a type and a title")
	}
	m := newMask(c.red, r.GetSecretFields())
	line := func(s string) string {
		s = m.red.String(s)
		if len(s) > maxLine {
			s = strings.ToValidUTF8(s[:maxLine], "") + "..."
		}
		return s
	}
	attrs = map[string]any{"title": line(r.GetTitle()), "result": line(r.GetResult()), "duration_ms": r.GetDurationMs()}
	if r.GetError() != "" {
		attrs["error"] = line(r.GetError())
	}
	if r.GetSignIn() {
		attrs["sign_in"] = true
	}
	// the bodies of a sign-in are dropped here too: a plugin may not use the SDK
	body := func(b *pluginv1.Body) map[string]any {
		if b == nil || r.GetSignIn() {
			return nil
		}
		return m.body(b)
	}
	bodies := func(list []*pluginv1.Body) []any {
		if r.GetSignIn() {
			return nil
		}
		return m.bodies(list)
	}
	var tells []any
	switch r.GetType() {
	case pluginv1.RequestType_REQUEST_TYPE_HTTP:
		h := r.GetHttp()
		if h == nil {
			return bad("the type is http, and its details are not there")
		}
		attrs["type"] = "http"
		one := map[string]any{"method": line(h.GetMethod()), "url": m.address(h.GetUrl()), "request_headers": m.headers(h.GetRequestHeaders()),
			"status": h.GetStatus(), "response_headers": m.headers(h.GetResponseHeaders())}
		set(one, "request", body(h.GetRequest()))
		set(one, "response", body(h.GetResponse()))
		attrs["http"] = one
		tells = []any{one["method"], one["url"], one["request"], one["status"], one["response"]}
	case pluginv1.RequestType_REQUEST_TYPE_GRPC:
		h := r.GetGrpc()
		if h == nil {
			return bad("the type is grpc, and its details are not there")
		}
		attrs["type"] = "grpc"
		one := map[string]any{"target": line(h.GetTarget()), "method": line(h.GetMethod()), "client_stream": h.GetClientStream(), "server_stream": h.GetServerStream(),
			"request_metadata": m.headers(h.GetRequestMetadata()), "requests": bodies(h.GetRequests()), "request_count": h.GetRequestCount(),
			"code": h.GetCode(), "message": line(h.GetMessage()), "status_details": bodies(h.GetStatusDetails()),
			"response_metadata": m.headers(h.GetResponseMetadata()), "responses": bodies(h.GetResponses()), "response_count": h.GetResponseCount()}
		attrs["grpc"] = one
		tells = []any{one["target"], one["method"], one["requests"], one["request_count"], one["code"], one["message"], one["responses"], one["response_count"]}
	case pluginv1.RequestType_REQUEST_TYPE_TEXT:
		h := r.GetText()
		if h == nil {
			return bad("the type is text, and its details are not there")
		}
		attrs["type"] = "text"
		attrs["text"] = map[string]any{"request": h.GetRequest(), "response": h.GetResponse()}
		tells = []any{h.GetRequest(), h.GetResponse()}
	default:
		attrs["type"] = fmt.Sprintf("unknown:%d", r.GetType())
	}
	b, err := json.Marshal([]any{attrs["type"], attrs["title"], attrs["result"], attrs["error"], tells})
	if err != nil {
		return bad("%v", err)
	}
	return attrs, string(b), nil
}

// set puts a body into the fields, if there is one.
func set(fields map[string]any, name string, body map[string]any) {
	if body != nil {
		fields[name] = body
	}
}

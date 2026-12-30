package sdk

import (
	"context"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

const (
	// maxRecorded is how much of a body travels to the engine, which shows less
	// but reads JSON as a whole, to mask it.
	maxRecorded = 1 << 20
	// maxMessages is how many messages of a gRPC stream are recorded each way.
	maxMessages = 10
	// maxReport is how long a report may take, after the call has ended too.
	maxReport = 10 * time.Second
)

// Text is a request that is neither HTTP nor gRPC, for Ctx.Report.
type Text struct {
	Title    string // one line, such as "run uname in web1"
	Result   string // one line, such as "exit code 0"
	Request  string // what was asked for
	Response string // what came back
	Took     time.Duration
	Err      error // no answer came
}

// Report tells of a request that the operation made, with its answer, for people
// who look at the run. Requests over HTTP and gRPC need no call of it: see
// HTTPRecorder and GRPCRecorder. Never put a secret in it.
func (c Ctx) Report(t Text) {
	callOf(c).report(&pluginv1.ReportRequest{
		Type: pluginv1.RequestType_REQUEST_TYPE_TEXT, Title: t.Title, Result: t.Result, DurationMs: t.Took.Milliseconds(), Error: said(t.Err),
		Details: &pluginv1.ReportRequest_Text{Text: &pluginv1.TextRequest{Request: t.Request, Response: t.Response}},
	})
}

// said is the text of an error; empty for none.
func said(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// recording is where the requests of one call of an operation go. It travels in
// the context, as a client is made once for an endpoint, and used by many calls.
type recording struct {
	handle string
	events pluginv1.EventsClient

	mu   sync.Mutex
	open []*pending
	err  error // the first report that failed
	over bool
}

type recordingKey struct{}

// callOf is the recording of the call that ctx belongs to; nil if it is none, as
// when an endpoint is opened. The methods of a nil recording do nothing.
func callOf(ctx context.Context) *recording {
	r, _ := ctx.Value(recordingKey{}).(*recording)
	return r
}

// report sends a report to the engine.
func (r *recording) report(q *pluginv1.ReportRequest) {
	if r == nil {
		return
	}
	q.Handle = r.handle
	// the context of the call may have ended, which is when it matters most
	ctx, cancel := context.WithTimeout(context.Background(), maxReport)
	defer cancel()
	// a sidera older than Report has no place for it, which is no reason to fail
	if _, err := r.events.Report(ctx, q); err != nil && status.Code(err) != codes.Unimplemented {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.over {
			slog.Warn("a request that ended after its call is not recorded", "title", q.GetTitle(), "err", err)
		} else if r.err == nil {
			r.err = FromStatus(err)
		}
	}
}

// finish reports what is still open, as a body that nobody read to its end, and
// says whether all of it was recorded: a run without its record is not allowed.
func (r *recording) finish() error {
	r.mu.Lock()
	open := slices.Clone(r.open)
	r.mu.Unlock()
	for _, p := range open {
		p.done()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.over = true
	if r.err != nil {
		return Errorf("not_recorded", "a request was made, but it could not be recorded: %v", r.err)
	}
	return nil
}

// pending is a request whose answer still comes. Its report is made when it is
// done, once.
type pending struct {
	r    *recording
	once sync.Once
	make func() *pluginv1.ReportRequest
}

// begin notes a request under way.
func (r *recording) begin(report func() *pluginv1.ReportRequest) *pending {
	p := &pending{r: r, make: report}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.open = append(r.open, p)
	return p
}

func (p *pending) done() {
	p.once.Do(func() {
		p.r.report(p.make())
		p.r.mu.Lock()
		defer p.r.mu.Unlock()
		p.r.open = slices.DeleteFunc(p.r.open, func(x *pending) bool { return x == p })
	})
}

// copied keeps the start of what passes, and its size.
type copied struct {
	mu   sync.Mutex
	kept []byte
	size int64
}

func (c *copied) add(p []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.size += int64(len(p))
	c.kept = append(c.kept, p[:min(len(p), maxRecorded-len(c.kept))]...)
}

func (c *copied) body(contentType string) *pluginv1.Body {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.size == 0 {
		return nil
	}
	return &pluginv1.Body{ContentType: contentType, Content: slices.Clone(c.kept), Size: c.size}
}

// watched is a body that is copied while it is read.
type watched struct {
	io.ReadCloser
	copied
	closed func() // may be nil
}

func (w *watched) Read(p []byte) (int, error) {
	n, err := w.ReadCloser.Read(p)
	w.add(p[:n])
	if err != nil && w.closed != nil {
		w.closed() // its end, or no more of it
	}
	return n, err
}

func (w *watched) Close() error {
	err := w.ReadCloser.Close()
	if w.closed != nil {
		w.closed()
	}
	return err
}

// HTTPRecorder is a transport that records the requests of the operation, with
// their answers, for people who look at the run:
//
//	client := &http.Client{Transport: sdk.HTTPRecorder{Next: transport}}
//
// It finds the operation in the context of each request, so that one client
// serves many calls; a request without one, as of connect, is not recorded. It
// passes on every byte and error as it came. The engine masks the headers, the
// parameters and the bodies.
type HTTPRecorder struct {
	Next http.RoundTripper // nil: http.DefaultTransport
	// SignIn says which requests are to sign in, or have secrets that no name
	// gives away: neither their bodies nor those of the answers are recorded.
	SignIn func(*http.Request) bool
	// SecretFields are names of fields, parameters and headers whose values are
	// secrets, besides those that say so, such as "password": "adminPass".
	SecretFields []string
}

// RoundTrip sends a request. Its report is made when the body of the answer has
// been read or closed.
func (h HTTPRecorder) RoundTrip(r *http.Request) (*http.Response, error) {
	next := h.Next
	if next == nil {
		next = http.DefaultTransport
	}
	call := callOf(r.Context())
	if call == nil {
		return next.RoundTrip(r)
	}
	at := *r.URL
	at.User, at.RawQuery, at.Fragment = nil, "", ""
	details := &pluginv1.HTTPRequest{Method: r.Method, Url: r.URL.String(), RequestHeaders: headers(r.Header)}
	if details.Method == "" {
		details.Method = http.MethodGet
	}
	report := &pluginv1.ReportRequest{
		Type: pluginv1.RequestType_REQUEST_TYPE_HTTP, Title: details.Method + " " + at.String(), SecretFields: h.SecretFields,
		SignIn: h.SignIn != nil && h.SignIn(r), Details: &pluginv1.ReportRequest_Http{Http: details},
	}
	sent, asked := &watched{}, r
	if r.Body != nil && r.Body != http.NoBody {
		sent.ReadCloser = r.Body
		c := *r // a transport may not change the request
		c.Body = sent
		asked = &c
	}
	// the bodies are those of now, unless the plugin says not to record them
	fill := func(got *copied, contentType string) *pluginv1.ReportRequest {
		details.Request = sent.body(r.Header.Get("Content-Type"))
		details.Response = got.body(contentType)
		if report.GetSignIn() {
			details.Request, details.Response = nil, nil
		}
		return report
	}
	start := time.Now()
	resp, err := next.RoundTrip(asked)
	report.DurationMs = time.Since(start).Milliseconds()
	if err != nil {
		report.Error = err.Error()
		call.report(fill(&copied{}, ""))
		return resp, err
	}
	report.Result = resp.Status
	details.Status, details.ResponseHeaders = int32(resp.StatusCode), headers(resp.Header) //nolint:gosec // three digits
	if resp.StatusCode == http.StatusSwitchingProtocols || resp.Body == nil {
		call.report(fill(&copied{}, "")) // what follows is another protocol
		return resp, nil
	}
	got := &watched{ReadCloser: resp.Body}
	p := call.begin(func() *pluginv1.ReportRequest { return fill(&got.copied, resp.Header.Get("Content-Type")) })
	got.closed = p.done
	resp.Body = got
	return resp, nil
}

// headers are those of a request, by name.
func headers(h http.Header) (out []*pluginv1.Header) {
	for _, name := range slices.Sorted(maps.Keys(h)) {
		for _, v := range h[name] {
			out = append(out, &pluginv1.Header{Name: name, Value: v})
		}
	}
	return out
}

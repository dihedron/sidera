package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/dihedron/sidera/internal/event"
	"github.com/dihedron/sidera/internal/redact"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
	"github.com/dihedron/sidera/pkg/sdk"
)

const lineBreak = "first line\nsecond \"line\""

// requests are the events that an operation leaves which does what do says.
func requests(t *testing.T, do func(ctx sdk.Ctx) error) ([]map[string]any, error) {
	t.Helper()
	p := &sdk.Plugin{Name: "demo", Version: "1.0.0", Sidera: "[0.1.0,)", Namespaces: []sdk.Namespace{
		{Name: "demo", Operations: []sdk.Operation{sdk.LocalOp[none, none]{Name: "do", Apply: func(ctx sdk.Ctx, _ none, _ sdk.Plan[none]) (none, error) { return none{}, do(ctx) }}}},
		{Name: "cloud", Operations: []sdk.Operation{sdk.LocalOp[none, none]{Name: "idle", Apply: func(sdk.Ctx, none, sdk.Plan[none]) (none, error) { return none{}, nil }}}},
	}}
	out, red := &sink{}, redact.New()
	red.Add(lineBreak)
	red.Add("known-secret")
	bus := event.NewBus("20261230T080000Z-000000", red, nil, out)
	set, err := Embed(t.Context(), p, Options{Events: bus, Redactor: red})
	if err != nil {
		t.Fatal(err)
	}
	defer set.Close()
	_, err = runSet(t, set, bus, red, "def main(ctx):\n    demo.do()\n")
	var got []map[string]any
	for _, e := range out.got {
		if e.Type == event.Request {
			got = append(got, e.Attrs)
		}
	}
	for _, s := range []string{"hidden", "known-secret", "second", "c2Vjb25k"} {
		if strings.Contains(out.text(), s) {
			t.Errorf("%q in %s", s, out.text())
		}
	}
	return got, err
}

// at is a field of an event, by its path.
func at(m map[string]any, path string) any {
	var v any = m
	for _, k := range strings.Split(path, ".") {
		x, _ := v.(map[string]any)
		v = x[k]
	}
	return v
}

func TestRecordHTTP(t *testing.T) {
	big := strings.Repeat("x", 3<<20)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		w.Header().Set("X-Subject-Token", "hidden-token")
		switch r.URL.Path {
		case "/servers":
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Location", "http://"+"u:hidden@x/1?signature=hidden&a=1&sig=hidden&jwt=hidden")
			w.WriteHeader(http.StatusAccepted)
			_, _ = fmt.Fprintf(w, `{"z": %d, "adminPass": "hidden-1", "a": [{"private_key": {"hidden": 1}, "ok": 1.50, "apiKey": null}], "b": "<known-secret>", "url": "https://x/f?sp=r&sig=hidden"}`, len(b))
		case "/big":
			_, _ = io.WriteString(w, big)
		case "/login":
			_, _ = io.WriteString(w, `{"harmless": "hidden-2"}`)
		}
	}))
	defer srv.Close()
	client := &http.Client{Transport: sdk.HTTPRecorder{SecretFields: []string{"adminPass"}, SignIn: func(r *http.Request) bool { return r.URL.Path == "/login" }}}
	send := func(ctx context.Context, method, path, kind, body string) (string, error) {
		r, err := http.NewRequestWithContext(ctx, method, srv.URL+path, strings.NewReader(body))
		if err != nil {
			return "", err
		}
		r.Header.Set("Content-Type", kind)
		r.Header.Set("X-Auth-Token", "hidden-3")
		a, err := client.Do(r)
		if err != nil {
			return "", err
		}
		defer func() { _ = a.Body.Close() }()
		b, err := io.ReadAll(a.Body)
		return string(b), err
	}
	secret, _ := json.Marshal(map[string]string{"cert": lineBreak})
	got, err := requests(t, func(ctx sdk.Ctx) error {
		body, err := send(ctx, "POST", "/servers?api_key=hidden&limit=5&q=known%2Dsecret", "application/json", string(secret))
		if err != nil || !strings.Contains(body, "hidden-1") {
			return fmt.Errorf("the plugin does not get what came: %s, %w", body, err)
		}
		if body, err = send(ctx, "GET", "/big", "text/plain", "hidden text"); err != nil || body != big {
			return fmt.Errorf("%d bytes, %w", len(body), err)
		}
		if _, err = send(ctx, "POST", "/login", "application/x-www-form-urlencoded", "user=a&x=hidden"); err != nil {
			return err
		}
		if _, err = send(ctx, "POST", "/form", "application/x-www-form-urlencoded", "user=a+b&password=hidden&bad=%zz"); err != nil {
			return err
		}
		r, _ := http.NewRequestWithContext(ctx, "GET", "http://127.0.0.1:1/", nil)
		if _, err = client.Do(r); err == nil { //nolint:bodyclose // there is none
			return errors.New("somebody answered")
		}
		// nobody closes this one, and the end of the operation finds it
		r, _ = http.NewRequestWithContext(ctx, "GET", srv.URL+"/left", nil)
		_, err = client.Do(r) //nolint:bodyclose // on purpose
		return err
	})
	if err != nil || len(got) != 6 {
		t.Fatalf("%d requests, %v", len(got), err)
	}
	host := strings.TrimPrefix(srv.URL, "http://")
	for _, w := range []struct {
		n    int
		path string
		want any
	}{
		{0, "type", "http"}, {0, "title", "POST http://" + host + "/servers"}, {0, "result", "202 Accepted"}, {0, "http.status", int32(202)},
		{0, "http.url", "http://" + host + "/servers?api_key=***&limit=5&q=***"},
		{0, "http.request.text", `{"cert": "***"}`},
		{0, "http.response.text", fmt.Sprintf(`{"z": %d, "adminPass": "***", "a": [{"private_key": "***", "ok": 1.50, "apiKey": null}], "b": "<***>", "url": "https://x/f?sp=r&sig=***"}`, len(secret))},
		{1, "http.response.size", int64(3 << 20)}, {1, "http.response.text", nil}, {1, "http.request.text", nil}, {1, "http.request.size", int64(11)},
		{2, "sign_in", true}, {2, "http.request", nil}, {2, "http.response", nil},
		{3, "http.request.text", "user=a+b&password=***&***"},
		{4, "http.status", int32(0)}, {5, "result", "200 OK"},
	} {
		if v := at(got[w.n], w.path); fmt.Sprint(v) != fmt.Sprint(w.want) {
			t.Errorf("%d, %s: %v, want %v", w.n, w.path, v, w.want)
		}
	}
	if e, _ := got[4]["error"].(string); !strings.Contains(e, "refused") {
		t.Errorf("no answer: %q", e)
	}
	headers := fmt.Sprint(at(got[0], "http.request_headers"), at(got[0], "http.response_headers"))
	for _, want := range []string{"[X-Auth-Token ***]", "[Content-Type application/json]", "[X-Subject-Token ***]", "[Location http://x/1?signature=***&a=1&sig=***&jwt=***]"} {
		if !strings.Contains(headers, want) {
			t.Errorf("no %s in %s", want, headers)
		}
	}
}

// echo is a service whose methods answer what they get; "fail" is refused.
func echo(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	many := func(_ any, s grpc.ServerStream) error {
		_ = s.SetHeader(metadata.Pairs("x-request-id", "r-1", "session", "hidden"))
		for {
			m := &wrapperspb.StringValue{}
			if err := s.RecvMsg(m); err != nil {
				return nil
			}
			if m.GetValue() == "fail" {
				return status.Error(codes.PermissionDenied, "not you, known-secret")
			}
			if err := s.SendMsg(m); err != nil {
				return err
			}
		}
	}
	one := func(_ any, s grpc.ServerStream) error {
		m, n := &wrapperspb.StringValue{}, 0
		for ; s.RecvMsg(m) == nil; n++ {
		}
		return s.SendMsg(wrapperspb.Int64(int64(n)))
	}
	srv := grpc.NewServer()
	srv.RegisterService(&grpc.ServiceDesc{ServiceName: "test.Echo", HandlerType: (*any)(nil), Streams: []grpc.StreamDesc{
		{StreamName: "Many", Handler: many, ClientStreams: true, ServerStreams: true}, {StreamName: "Count", Handler: one, ClientStreams: true},
	}}, nil)
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(srv.Stop)
	return l.Addr().String()
}

func TestRecordGRPC(t *testing.T) {
	addr := echo(t)
	conn, err := grpc.NewClient(addr, append(sdk.GRPCRecorder{SignIn: func(m string) bool { return strings.HasSuffix(m, "/Login") }}.DialOptions(), grpc.WithTransportCredentials(insecure.NewCredentials()))...)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	got, err := requests(t, func(c sdk.Ctx) error {
		ctx := metadata.AppendToOutgoingContext(c, "authorization", "Bearer hidden", "x-request-id", "q-1")
		out := &wrapperspb.StringValue{}
		if err := conn.Invoke(ctx, "/test.Echo/Many", wrapperspb.String("hello"), out); err != nil || out.GetValue() != "hello" {
			return fmt.Errorf("%v, %w", out, err)
		}
		if err := conn.Invoke(ctx, "/test.Echo/Many", wrapperspb.String("fail"), out); status.Code(err) != codes.PermissionDenied {
			return fmt.Errorf("refused: %w", err)
		}
		if err := conn.Invoke(ctx, "/test.Echo/Login", wrapperspb.String("hidden"), out); status.Code(err) != codes.Unimplemented {
			return fmt.Errorf("login: %w", err)
		}
		s, err := conn.NewStream(ctx, &grpc.StreamDesc{ClientStreams: true, ServerStreams: true}, "/test.Echo/Many")
		if err != nil {
			return err
		}
		for i := range 25 {
			if err := s.SendMsg(wrapperspb.String(fmt.Sprint(i))); err != nil {
				return err
			}
			if err := s.RecvMsg(out); err != nil {
				return err
			}
		}
		_ = s.CloseSend()
		if err := s.RecvMsg(out); !errors.Is(err, io.EOF) {
			return err
		}
		if s, err = conn.NewStream(ctx, &grpc.StreamDesc{ClientStreams: true}, "/test.Echo/Count"); err != nil {
			return err
		}
		_ = s.SendMsg(wrapperspb.Bytes([]byte("hidden bytes")))
		_ = s.CloseSend()
		n := &wrapperspb.Int64Value{}
		if err := s.RecvMsg(n); err != nil || n.GetValue() != 1 {
			return fmt.Errorf("%v, %w", n, err)
		}
		// one that the operation leaves open
		_, err = conn.NewStream(ctx, &grpc.StreamDesc{ClientStreams: true, ServerStreams: true}, "/test.Echo/Many")
		return err
	})
	if err != nil || len(got) != 6 {
		t.Fatalf("%d requests, %v", len(got), err)
	}
	for _, w := range []struct {
		n    int
		path string
		want string
	}{
		{0, "type", "grpc"}, {0, "title", "test.Echo/Many at " + addr}, {0, "result", "OK"}, {0, "grpc.target", addr},
		{0, "grpc.request_metadata", "[[authorization ***] [x-request-id q-1]]"},
		{0, "grpc.requests", "[map[content_type:application/json size:7 text:\"hello\"]]"},
		{1, "result", "PermissionDenied: not you, ***"}, {1, "grpc.code", "7"}, {1, "grpc.responses", "[]"},
		{2, "grpc.requests", "[]"}, {2, "grpc.request_count", "1"}, {2, "sign_in", "true"},
		{3, "grpc.request_count", "25"}, {3, "grpc.response_count", "25"}, {3, "result", "OK"}, {3, "grpc.client_stream", "true"},
		{4, "grpc.requests", "[map[content_type:application/json size:12 text:\"(12 bytes)\"]]"}, {4, "grpc.responses", "[map[content_type:application/json size:3 text:\"1\"]]"},
		{5, "result", "Unknown: the operation ended before the stream did"},
	} {
		if v := fmt.Sprint(at(got[w.n], w.path)); v != w.want {
			t.Errorf("%d, %s: %v, want %v", w.n, w.path, v, w.want)
		}
	}
	if n := len(at(got[3], "grpc.requests").([]any)); n != 10 {
		t.Errorf("%d messages of a stream", n)
	}
	if md := fmt.Sprint(at(got[3], "grpc.response_metadata")); !strings.Contains(md, "[x-request-id r-1]") || !strings.Contains(md, "[session ***]") {
		t.Errorf("metadata %s", md)
	}
}

// What repeats is counted, a call has an end to what it may record, and a type
// of a newer plugin has its title.
func TestReport(t *testing.T) {
	got, err := requests(t, func(ctx sdk.Ctx) error {
		for range 300 {
			ctx.Report(sdk.Text{Title: "is it there", Result: "no", Request: "stat known-secret"})
		}
		ctx.Report(sdk.Text{Title: "is it there", Result: "yes", Err: errors.New("but broken")})
		for i := range 600 {
			ctx.Report(sdk.Text{Title: fmt.Sprint("step ", i)})
		}
		return nil
	})
	if err != nil || len(got) != 502 {
		t.Fatalf("%d requests, %v", len(got), err)
	}
	for n, want := range map[int]string{
		0:   "map[request:stat *** response:] <nil> is it there",
		1:   "<nil> 299 is it there",
		2:   "map[request: response:] <nil> is it there",
		501: "<nil> <nil> 102 more requests, which are not recorded",
	} {
		if s := fmt.Sprint(got[n]["text"], " ", got[n]["repeated"], " ", got[n]["title"]); s != want {
			t.Errorf("%d: %s, want %s", n, s, want)
		}
	}

	c := &callbacks{}
	attrs, _, err := c.request(&pluginv1.ReportRequest{Type: 7, Title: "query\n" + strings.Repeat("x", 5000), Result: "3 rows"})
	if err != nil || attrs["type"] != "unknown:7" || attrs["result"] != "3 rows" || len(attrs["title"].(string)) > 1100 {
		t.Errorf("a type to come: %v, %v", attrs, err)
	}
	for _, r := range []*pluginv1.ReportRequest{
		{Title: "x"}, {Type: 1, Title: "x"}, {Type: 2}, {Type: 3, Title: "x", Details: &pluginv1.ReportRequest_Http{Http: &pluginv1.HTTPRequest{}}},
		{Type: 2, Title: "x", Details: &pluginv1.ReportRequest_Text{Text: &pluginv1.TextRequest{}}},
	} {
		if _, _, err := c.request(r); status.Code(err) != codes.InvalidArgument {
			t.Errorf("%v: %v", r, err)
		}
	}
	// a sign-in has no bodies, whoever sends it
	attrs, _, err = c.request(&pluginv1.ReportRequest{Type: 2, Title: "x", SignIn: true, Details: &pluginv1.ReportRequest_Http{Http: &pluginv1.HTTPRequest{Request: &pluginv1.Body{Content: []byte(`1`), Size: 1}}}})
	if err != nil || at(attrs, "http.request") != nil {
		t.Errorf("a sign-in: %v, %v", attrs, err)
	}
	if _, err := c.Report(t.Context(), &pluginv1.ReportRequest{Handle: "stolen"}); status.Code(err) != codes.PermissionDenied {
		t.Errorf("a handle of nobody: %v", err)
	}
}

// An operation whose requests cannot be recorded fails.
func TestReportRefused(t *testing.T) {
	_, err := requests(t, func(ctx sdk.Ctx) error { ctx.Report(sdk.Text{}); return nil })
	if err == nil || !strings.Contains(err.Error(), "a request was made, but it could not be recorded") {
		t.Errorf("%v", err)
	}
}

// FuzzMask: nothing of what a sensitive field or a known secret holds comes out,
// and what comes out is of the same kind.
// The error of a download names the address that it was sent on to, which is as
// good as a password while it lasts.
func TestMaskAddressesInText(t *testing.T) {
	m := newMask(nil, nil)
	for in, want := range map[string]string{
		`Get "https://x/f?sp=r&sig=abc&jwt=d.e.f": dial tcp: refused`: `Get "https://x/f?sp=r&sig=***&jwt=***": dial tcp: refused`,
		"https://x/f?X-Amz-Signature=abc and http://y/?a=1 too":       "https://x/f?X-Amz-Signature=*** and http://y/?a=1 too",
		"GET http://x/f":      "GET http://x/f",
		"why? design=1&sig=2": "why? design=1&sig=2",
	} {
		if got := m.text(in); got != want {
			t.Errorf("%q became %q, want %q", in, got, want)
		}
	}
	// only whole names: these say something to a person
	if got := m.address("http://x/?design=a&signal=b"); got != "http://x/?design=a&signal=b" {
		t.Error(got)
	}
}

func FuzzMask(f *testing.F) {
	for _, s := range []string{`{"password": "zq7hidden"}`, `{"a": [{"x-token": ["zq7hidden"]}], "b": "zq7hidden"}`, `{"\u0070assword": "zq7hidden", "password": 1}`, `password=zq7hidden&a=%7aq7hidden`, "http://" + `zq7hidden:zq7hidden@h/p?api_key=zq7hidden#zq7hidden`, `"zq7\u0068idden"`} {
		f.Add(s)
	}
	red := redact.New()
	red.Add("zq7hidden")
	f.Fuzz(func(t *testing.T, s string) {
		m := newMask(red, nil)
		text, ok := m.json([]byte(s))
		if ok != json.Valid([]byte(s)) || ok && !json.Valid([]byte(text)) {
			t.Errorf("%q became %q", s, text)
		}
		for _, out := range []string{text, m.form(s), m.address(s)} {
			if strings.Contains(out, "zq7hidden") {
				t.Errorf("%q leaves %q", s, out)
			}
		}
	})
}

package sdk

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/known/anypb"

	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

// GRPCRecorder records the calls of a gRPC client, with their answers, for people
// who look at the run:
//
//	conn, err := grpc.NewClient(target, append(options, sdk.GRPCRecorder{}.DialOptions()...)...)
//
// As with HTTPRecorder, one connection serves many calls of operations, and what
// belongs to none is not recorded. Of a stream it records the first messages each
// way, and the number of all. Fields that their .proto marks with debug_redact
// are masked, and those of type bytes appear by size.
type GRPCRecorder struct {
	// SignIn says which methods, such as "/auth.v1.Auth/Login", have secrets that
	// no name gives away: their messages are not recorded.
	SignIn func(method string) bool
	// SecretFields are as in HTTPRecorder, by the names that the JSON of a
	// message has or those of its .proto.
	SecretFields []string
}

// DialOptions are for grpc.NewClient.
func (g GRPCRecorder) DialOptions() []grpc.DialOption {
	return []grpc.DialOption{grpc.WithChainUnaryInterceptor(g.unary), grpc.WithChainStreamInterceptor(g.stream)}
}

// messages are the first of those that went one way.
type messages struct {
	kept  []*pluginv1.Body
	bytes int
	count int64
}

func (m *messages) add(x any) {
	m.count++
	if len(m.kept) == maxMessages {
		return
	}
	b := message(x)
	if m.bytes += len(b.GetContent()); m.bytes > maxRecorded {
		b.Content = nil
	}
	m.kept = append(m.kept, b)
}

// exchange is one call under way.
type exchange struct {
	mu            sync.Mutex
	report        *pluginv1.ReportRequest
	details       *pluginv1.GRPCRequest
	start         time.Time
	sent, got     messages
	header, trail metadata.MD
	end           error
}

func (g GRPCRecorder) exchange(ctx context.Context, cc *grpc.ClientConn, method string, client, server bool) *exchange {
	md, _ := metadata.FromOutgoingContext(ctx)
	target := cc.Target()
	if i := strings.LastIndex(target, "/"); i >= 0 && strings.Contains(target, "://") {
		target = target[i+1:] // dns:///host:port
	}
	d := &pluginv1.GRPCRequest{Target: target, Method: strings.TrimPrefix(method, "/"), ClientStream: client, ServerStream: server, RequestMetadata: pairs(md)}
	return &exchange{start: time.Now(), details: d, report: &pluginv1.ReportRequest{
		Type: pluginv1.RequestType_REQUEST_TYPE_GRPC, Title: d.GetMethod() + " at " + target, SecretFields: g.SecretFields,
		SignIn: g.SignIn != nil && g.SignIn(method), Details: &pluginv1.ReportRequest_Grpc{Grpc: d},
	}}
}

// made is the report of what has happened so far.
func (e *exchange) made() *pluginv1.ReportRequest {
	e.mu.Lock()
	defer e.mu.Unlock()
	d, s := e.details, status.Convert(e.end)
	e.report.DurationMs = time.Since(e.start).Milliseconds()
	e.report.Result = s.Code().String()
	if s.Message() != "" {
		e.report.Result += ": " + s.Message()
	}
	d.Code, d.Message = int32(s.Code()), s.Message() //nolint:gosec // one of 17
	d.ResponseMetadata = append(pairs(e.header), pairs(e.trail)...)
	d.RequestCount, d.ResponseCount = e.sent.count, e.got.count
	if !e.report.GetSignIn() {
		d.Requests, d.Responses = e.sent.kept, e.got.kept
		for _, x := range s.Proto().GetDetails() {
			d.StatusDetails = append(d.StatusDetails, message(x))
		}
	}
	return e.report
}

func (g GRPCRecorder) unary(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, next grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	call := callOf(ctx)
	if call == nil {
		return next(ctx, method, req, reply, cc, opts...)
	}
	e := g.exchange(ctx, cc, method, false, false)
	e.sent.add(req)
	e.end = next(ctx, method, req, reply, cc, append(slices.Clone(opts), grpc.Header(&e.header), grpc.Trailer(&e.trail))...)
	if e.end == nil {
		e.got.add(reply)
	}
	call.report(e.made())
	return e.end
}

func (g GRPCRecorder) stream(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, next grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
	call := callOf(ctx)
	if call == nil {
		return next(ctx, desc, cc, method, opts...)
	}
	e := g.exchange(ctx, cc, method, desc.ClientStreams, desc.ServerStreams)
	s, err := next(ctx, desc, cc, method, opts...)
	if err != nil {
		e.end = err
		call.report(e.made())
		return nil, err
	}
	e.end = status.Error(codes.Unknown, "the operation ended before the stream did") // until it does
	return &watchedStream{ClientStream: s, e: e, p: call.begin(e.made), many: desc.ServerStreams}, nil
}

// watchedStream records the messages of a stream as they pass.
type watchedStream struct {
	grpc.ClientStream
	e    *exchange
	p    *pending
	many bool // answers come until an error, which io.EOF is too
}

func (w *watchedStream) SendMsg(m any) error {
	err := w.ClientStream.SendMsg(m)
	if err == nil {
		w.e.mu.Lock()
		defer w.e.mu.Unlock()
		w.e.sent.add(m)
	}
	return err
}

func (w *watchedStream) RecvMsg(m any) error {
	err := w.ClientStream.RecvMsg(m)
	w.e.mu.Lock()
	if err == nil {
		w.e.got.add(m)
	}
	ended := err != nil || !w.many
	if ended {
		w.e.end = err
		if errors.Is(err, io.EOF) {
			w.e.end = nil
		}
		w.e.header, _ = w.Header() // it is there, as the stream has ended
		w.e.trail = w.Trailer()
	}
	w.e.mu.Unlock()
	if ended {
		w.p.done()
	}
	return err
}

// pairs are the metadata of a call, by name; what is not text appears by size.
func pairs(md metadata.MD) (out []*pluginv1.Header) {
	for _, name := range slices.Sorted(maps.Keys(md)) {
		for _, v := range md[name] {
			if strings.HasSuffix(name, "-bin") {
				v = fmt.Sprintf("(%d bytes)", len(v))
			}
			out = append(out, &pluginv1.Header{Name: name, Value: v})
		}
	}
	return out
}

// message is a message as JSON, without what its .proto hides; only its size if
// it cannot be written so.
func message(x any) *pluginv1.Body {
	m, ok := x.(proto.Message)
	if !ok {
		return &pluginv1.Body{ContentType: "application/grpc"}
	}
	m = proto.Clone(m)
	sizes := map[int]bool{}
	hide(m.ProtoReflect(), sizes)
	b, err := protojson.Marshal(m)
	if err != nil { // such as an Any of a type that the plugin does not have
		return &pluginv1.Body{ContentType: "application/grpc", Size: int64(proto.Size(m))}
	}
	text := string(b)
	for n := range sizes {
		text = strings.ReplaceAll(text, `"`+base64.StdEncoding.EncodeToString(sized(n))+`"`, fmt.Sprintf(`"(%d bytes)"`, n))
	}
	return &pluginv1.Body{ContentType: "application/json", Content: []byte(text), Size: int64(len(text))}
}

// sized stands for n bytes until the message is JSON, which has them in base64.
func sized(n int) []byte { return fmt.Appendf(nil, "sidera: a field of %d bytes", n) }

// hide masks the fields of a message, at any depth, that are marked with
// debug_redact, and puts the size of the bytes in the place of each field of
// them.
func hide(m protoreflect.Message, sizes map[int]bool) {
	if a, ok := m.Interface().(*anypb.Any); ok {
		if inner, err := a.UnmarshalNew(); err == nil {
			hide(inner.ProtoReflect(), sizes)
			_ = a.MarshalFrom(inner) // it was one a moment ago
		}
		return
	}
	size := func(v protoreflect.Value) protoreflect.Value {
		n := len(v.Bytes())
		sizes[n] = true
		return protoreflect.ValueOfBytes(sized(n))
	}
	m.Range(func(f protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		if o, ok := f.Options().(*descriptorpb.FieldOptions); ok && o.GetDebugRedact() {
			if f.Kind() == protoreflect.StringKind && !f.IsList() {
				m.Set(f, protoreflect.ValueOfString("***"))
			} else {
				m.Clear(f)
			}
			return true
		}
		switch {
		case f.IsMap():
			of := f.MapValue()
			v.Map().Range(func(k protoreflect.MapKey, x protoreflect.Value) bool {
				if of.Message() != nil {
					hide(x.Message(), sizes)
				} else if of.Kind() == protoreflect.BytesKind {
					v.Map().Set(k, size(x))
				}
				return true
			})
		case f.IsList():
			for i := range v.List().Len() {
				if f.Message() != nil {
					hide(v.List().Get(i).Message(), sizes)
				} else if f.Kind() == protoreflect.BytesKind {
					v.List().Set(i, size(v.List().Get(i)))
				}
			}
		case f.Message() != nil:
			hide(v.Message(), sizes)
		case f.Kind() == protoreflect.BytesKind:
			m.Set(f, size(v))
		}
		return true
	})
}

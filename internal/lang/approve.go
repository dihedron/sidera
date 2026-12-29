package lang

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"
	"unicode/utf8"

	"go.starlark.net/starlark"

	"github.com/dihedron/sidera/internal/event"
	"github.com/dihedron/sidera/internal/sched"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

// approve() stops a course until a person says yes (.specs/sidera-approve.md).

// The limits of a question. The longest timeout is that of every duration, 30
// days.
const (
	MaxQuestion    = 1000 // characters
	minApprovalFor = time.Minute
)

// The error kinds of approve.
const (
	KindRefused = "approval_refused"
	KindNoReply = "approval_timeout"
)

// ApproveAsked is the name of the step that records that a question is open.
// The step after it, named approve, records the answer.
const ApproveAsked = "approve.asked"

// Question is what approve asks a person.
type Question struct {
	// Step names the question within its run.
	Step    string
	Message string
	// SecondPerson wants the answer of another person than the one who asked
	// for the run.
	SecondPerson bool
	Asked, Until time.Time
}

// Answer is what a person says to a Question.
type Answer struct {
	Yes         bool
	By, Comment string
	// At is when it was given; now, if it is zero.
	At time.Time
	// Second says that By is another person than the one who asked for the run.
	Second bool
}

// approval describes approve as operations are, for its events, its record in
// the state store, and mock.op. No plugin has it.
var approval = sync.OnceValue(func() *Operation {
	text, yes := pluginv1.Kind_KIND_STRING, pluginv1.Kind_KIND_BOOL
	field := func(name string, k pluginv1.Kind) *pluginv1.Field {
		return &pluginv1.Field{Name: name, Type: &pluginv1.Type{Kind: k}}
	}
	o := &Operation{Plugin: "sidera", Desc: &pluginv1.Operation{
		Name: "approve", Kind: pluginv1.OperationKind_OPERATION_KIND_LOCAL,
		Input:  &pluginv1.Schema{Fields: []*pluginv1.Field{field("message", text), field("timeout", pluginv1.Kind_KIND_DURATION), field("second_person", yes)}},
		Output: &pluginv1.Schema{Fields: []*pluginv1.Field{field("by", text), field("comment", text)}},
	}}
	var err, bad error
	o.in, err = schemaFrom(o.Desc.GetInput(), o.Name(), false, 0)
	o.out, bad = schemaFrom(o.Desc.GetOutput(), o.Name(), true, 0)
	if err = errors.Join(err, bad); err != nil {
		panic(err) // the schema above is wrong, whatever a caller does
	}
	return o
})

// operation is what a test may mock: an operation of a plugin, or approve.
func (r *runtime) operation(name string) *Operation {
	if name == approval().Name() {
		return approval()
	}
	return r.registry.Operation(name)
}

// builtinApprove is approve(message, timeout="24h", second_person=False).
//
// It takes two steps of the task: the first records when the question was
// asked, so that a resumed run asks the same one with the time that is left;
// the second records the answer. A run that ends to wait does so within the
// second, which is then not recorded.
func builtinApprove(thr *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var message, timeout, second starlark.Value = nil, starlark.String("24h"), starlark.False
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "message", &message, "timeout?", &timeout, "second_person?", &second); err != nil {
		return nil, err
	}
	tk, ctx, err := taskOf(thr)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.Name(), err)
	}
	if err := tk.Alone(); err != nil {
		return nil, fmt.Errorf("%s: %w: a run can only wait for a person while nothing else of it goes on", b.Name(), err)
	}
	o, r := approval(), runtimeOf(thr)
	in, err := o.in.build(map[string]starlark.Value{"message": message, "timeout": timeout, "second_person": second}, b.Name())
	if err != nil {
		return nil, err
	}
	ev := opEvents{o: o, r: r, task: tk.ID()}
	if ev.args, err = FromStarlark(in, MaskSecrets); err != nil {
		return nil, fmt.Errorf("%s%w", b.Name(), prefixed(err))
	}
	if r.checking() {
		if err := r.errTrapped(callSite(thr)); err != nil {
			return nil, fmt.Errorf("%s: %w", b.Name(), err)
		}
		if len(r.unknownsIn(in)) > 0 { // what the limits are for is not known yet
			ev.label = fmt.Sprint(r.describe(ev.args.(map[string]any)["message"]))
			return ev.wouldAsk()
		}
	}
	q := Question{Message: string(in.values["message"].(starlark.String)), SecondPerson: bool(in.values["second_person"].(starlark.Bool))}
	if n := utf8.RuneCountInString(q.Message); n < 1 || n > MaxQuestion {
		return nil, fmt.Errorf("%s: message has %d characters: want 1 to %d", b.Name(), n, MaxQuestion)
	}
	wait, err := ParseDuration(string(in.values["timeout"].(starlark.String)))
	if err != nil {
		return nil, fmt.Errorf("%s: timeout: %w", b.Name(), err)
	}
	if wait < minApprovalFor {
		return nil, fmt.Errorf("%s: timeout %s: want one minute at least", b.Name(), wait)
	}
	ev.label = q.Message
	if r.checking() {
		return ev.wouldAsk()
	}
	reply := &reply{}
	if r.testing() {
		if reply, err = r.approvalMock(ctx, thr, in); err != nil {
			return nil, err
		}
	}

	q.Step = tk.Next().String()
	asked, err := tk.Record(ctx, sched.Call{Op: ApproveAsked, Site: callSite(thr), Codec: timeCodec{}}, func(context.Context) (any, error) {
		return time.Now().UTC(), nil
	})
	if err != nil {
		return nil, err
	}
	q.Asked = asked.(time.Time)
	q.Until = q.Asked.Add(wait)
	ran := false
	v, err := tk.Record(ctx, sched.Call{Op: o.Name(), Site: callSite(thr), Codec: answerCodec{o, r}}, func(ctx context.Context) (any, error) {
		ran = true
		return r.ask(ctx, ev, q, reply)
	})
	if r.testing() {
		r.record(o.Name(), callValue(nil, nil, in, options{}))
	}
	a, _ := v.(*answer)
	if !ran && (err == nil || !errors.Is(err, sched.ErrStopped)) {
		ev.replayed(a, err)
	}
	if err != nil {
		return nil, err
	}
	return a.out, nil
}

// wouldAsk is approve in check mode: nobody is asked, and nobody can know the
// answer.
func (e opEvents) wouldAsk() (starlark.Value, error) {
	out, err := e.o.unknownOut(e.r, Scope{}, nil, nil, nil)
	if err != nil {
		return nil, err
	}
	e.start()
	e.emit(event.OpEnd, e.ok(&answer{skipped: true, reason: "would_ask", out: out}))
	return out, nil
}

// approvalMock is the answer that the test set for approve: yes, if it set
// none.
func (r *runtime) approvalMock(ctx context.Context, thr *starlark.Thread, in *Record) (*reply, error) {
	o := approval()
	r.mu.Lock()
	set := r.mocks[o.Name()] != nil
	r.mu.Unlock()
	if set {
		return r.replyTo(ctx, thr, o, callValue(nil, nil, in, options{}))
	}
	out, err := o.out.build(map[string]starlark.Value{"by": starlark.String("test"), "comment": starlark.String("")}, o.Name())
	return &reply{out: out}, err
}

// ask puts the question to whoever answers for this run, between the two
// events of the step. A run that ends meanwhile, to be resumed when there is
// an answer, leaves the step open: it has no op.end.
func (r *runtime) ask(ctx context.Context, ev opEvents, q Question, mocked *reply) (*answer, error) {
	ev.emit(event.OpStart, map[string]any{"args": ev.args, "question": q.Step, "until": q.Until.Format(time.RFC3339)})
	start := time.Now()
	a, err := r.answered(ctx, q, mocked)
	if ctx.Err() != nil {
		return nil, context.Cause(ctx)
	}
	took := time.Since(start)
	if err != nil {
		kind := "error"
		if oe := (*OpError)(nil); errors.As(err, &oe) {
			oe.Op, kind = ev.o.Name(), oe.Kind
		}
		ev.emit(event.OpEnd, map[string]any{"ok": false, "duration_ms": took.Milliseconds(), "error": err.Error(), "error_kind": kind, "question": q.Step})
		return nil, err
	}
	a.took = took
	end := ev.ok(a)
	end["question"] = q.Step
	ev.emit(event.OpEnd, end)
	return a, nil
}

// answered is the answer to q, as the step returns it: anything but a yes, in
// time and from who may give it, is an error.
func (r *runtime) answered(ctx context.Context, q Question, mocked *reply) (*answer, error) {
	if r.testing() {
		return mocked.answer()
	}
	if r.approve == nil {
		return nil, errors.New("approve: nobody can answer here")
	}
	wait, cancel := context.WithDeadline(ctx, q.Until)
	defer cancel()
	a, err := r.approve(wait, q)
	if a.At.IsZero() {
		a.At = time.Now()
	}
	switch {
	case err != nil && wait.Err() == nil:
		return nil, fmt.Errorf("approve: %w", err)
	case err != nil || a.At.After(q.Until):
		return nil, &OpError{Kind: KindNoReply, Message: "approve: nobody answered until " + q.Until.Format(time.RFC3339)}
	case q.SecondPerson && !a.Second:
		return nil, errors.New("approve: the course wants another person than the one who asked for the run, and it is not known who answers here")
	case !a.Yes:
		msg := "approve: refused by " + a.By
		if a.Comment != "" {
			msg += ": " + a.Comment
		}
		return nil, &OpError{Kind: KindRefused, Message: msg}
	}
	out, err := approval().out.build(map[string]starlark.Value{"by": starlark.String(a.By), "comment": starlark.String(a.Comment)}, "approve")
	if err != nil {
		return nil, err
	}
	return &answer{out: out}, nil
}

// timeCodec records a moment.
type timeCodec struct{}

func (timeCodec) Encode(v any) ([]byte, error) { return json.Marshal(v) }

func (timeCodec) Decode(b []byte) (any, error) {
	var t time.Time
	err := json.Unmarshal(b, &t)
	return t, err
}

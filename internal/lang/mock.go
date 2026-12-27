package lang

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
	"go.starlark.net/syntax"
)

// Test mode (.specs/sidera-course-test.md): every operation call is answered
// by the test's mocks, never by a plugin.

// TestMode is the mode of RunOptions for a test.
const TestMode = "test"

// mock is what mock.op said an operation answers.
type mock struct {
	op     *Operation
	answer starlark.Callable // per call; nil: the fields below
	reply
}

// reply is the answer to one call.
type reply struct {
	out     *Record
	changed bool
	diff    string
	fails   string // an error kind; "" for a success
	message string
}

func (r *runtime) testing() bool { return r.mode == TestMode }

// mockModule and assertModule are predeclared in test files only.
func mockModule() *starlarkstruct.Module {
	return &starlarkstruct.Module{Name: "mock", Members: starlark.StringDict{
		"op":    starlark.NewBuiltin("mock.op", builtinMockOp),
		"calls": starlark.NewBuiltin("mock.calls", builtinMockCalls),
	}}
}

// testRuntime is the runtime of the test that is running; the function name
// is refused anywhere else.
func testRuntime(thr *starlark.Thread, name string) (*runtime, error) {
	r := runtimeOf(thr)
	if r == nil || !r.testing() {
		return nil, fmt.Errorf("%s: only inside a test", name)
	}
	return r, nil
}

// builtinMockOp is mock.op(name, returns={}, changed=False, diff="",
// fails=None, message="", answer=None).
func builtinMockOp(thr *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var (
		name    string
		returns starlark.Value = starlark.None
		changed bool
		diff    string
		fails   starlark.Value = starlark.None
		message string
		answer  starlark.Value = starlark.None
	)
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "name", &name, "returns?", &returns, "changed?", &changed,
		"diff?", &diff, "fails?", &fails, "message?", &message, "answer?", &answer); err != nil {
		return nil, err
	}
	r, err := testRuntime(thr, b.Name())
	if err != nil {
		return nil, err
	}
	o := r.registry.Operation(name)
	if o == nil {
		return nil, fmt.Errorf("%s: no operation %s", b.Name(), name)
	}
	m := &mock{op: o}
	if answer != starlark.None {
		fn, ok := answer.(starlark.Callable)
		if !ok {
			return nil, fmt.Errorf("%s: answer: want a function, got %s", b.Name(), answer.Type())
		}
		m.answer = fn
	}
	if m.reply, err = makeReply(o, returns, changed, diff, fails, message); err != nil {
		return nil, fmt.Errorf("%s: %s: %w", b.Name(), name, err)
	}
	r.mu.Lock()
	r.mocks[name] = m
	r.mu.Unlock()
	return starlark.None, nil
}

// makeReply checks an answer against the operation's output schema.
func makeReply(o *Operation, returns starlark.Value, changed bool, diff string, fails starlark.Value, message string) (reply, error) {
	rp := reply{changed: changed, diff: diff, message: message}
	switch f := fails.(type) {
	case starlark.NoneType:
	case starlark.String:
		if !identifier(string(f)) {
			return rp, fmt.Errorf("fails: %q is not an error kind", string(f))
		}
		rp.fails = string(f)
	default:
		return rp, fmt.Errorf("fails: want an error kind, got %s", fails.Type())
	}
	given := map[string]starlark.Value{}
	switch v := returns.(type) {
	case starlark.NoneType:
	case *starlark.Dict:
		for _, kv := range v.Items() {
			k, ok := kv[0].(starlark.String)
			if !ok {
				return rp, fmt.Errorf("returns: want string keys, got %s", kv[0].Type())
			}
			given[string(k)] = kv[1]
		}
	default:
		return rp, fmt.Errorf("returns: want a dict, got %s", returns.Type())
	}
	if len(o.out.fields) == 0 && len(given) > 0 {
		return rp, errors.New("returns: the operation has no output")
	}
	for _, f := range o.out.fields {
		if _, ok := given[f]; !ok {
			if _, ok := o.out.defaults[f]; !ok {
				given[f] = zero(o.out.types[f])
			}
		}
	}
	out, err := o.out.build(given, "returns")
	if err != nil {
		return rp, err
	}
	rp.out = out
	return rp, nil
}

// zero is the value a mock returns for a field it leaves out.
func zero(t *Type) starlark.Value {
	switch t.kind {
	case "bool":
		return starlark.False
	case "int":
		return starlark.MakeInt(0)
	case "float":
		return starlark.Float(0)
	case "bytes":
		return starlark.Bytes("")
	case "secret":
		return &Secret{value: []byte("test-secret:")}
	case "duration":
		return starlark.String("1s") // the shortest a duration may be
	case "list":
		return starlark.NewList(nil)
	case "map":
		return starlark.NewDict(0)
	case "optional":
		return starlark.None
	case "enum":
		return starlark.String(t.values[0])
	case "record":
		d := starlark.NewDict(len(t.record.fields))
		for _, f := range t.record.fields {
			if _, ok := t.record.defaults[f]; !ok {
				_ = d.SetKey(starlark.String(f), zero(t.record.types[f]))
			}
		}
		return d
	}
	return starlark.String("") // string, path
}

// localAnswering marks a thread that runs the answer of a mock.
const localAnswering = "sidera.answering"

// callAnswer runs the answer function of a mock, one at a time in the whole
// test: tasks run at once, and the functions share what the test gives them,
// which nothing freezes. An answer may call an operation itself, whose answer
// runs inside it. One that waits for other tasks that call operations never
// ends by itself: ctx, the test's, ends it.
func (r *runtime) callAnswer(ctx context.Context, thr *starlark.Thread, m *mock, call starlark.Value) (starlark.Value, error) {
	if thr.Local(localAnswering) == nil {
		select {
		case r.answering <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		thr.SetLocal(localAnswering, true)
		defer func() {
			thr.SetLocal(localAnswering, nil)
			<-r.answering
		}()
	}
	return starlark.Call(thr, m.answer, starlark.Tuple{call}, nil)
}

// replyTo answers a call of o on the caller's thread: the mock's answer, or
// an error when there is none, which also fails the test.
func (r *runtime) replyTo(ctx context.Context, thr *starlark.Thread, o *Operation, call starlark.Value) (*reply, error) {
	r.mu.Lock()
	m := r.mocks[o.Name()]
	r.mu.Unlock()
	if m == nil && o.readsProject() {
		return nil, nil // a real read of the project's file
	}
	if m == nil {
		err := fmt.Errorf("no mock for %s (%s)", o.Name(), callSite(thr))
		r.mu.Lock()
		if r.unmocked == "" {
			r.unmocked = err.Error()
		}
		r.mu.Unlock()
		return nil, err
	}
	if m.answer == nil {
		rp := m.reply
		return &rp, nil
	}
	v, err := r.callAnswer(ctx, thr, m, call)
	if err != nil {
		return nil, fmt.Errorf("mock %s: answer: %w", o.Name(), err)
	}
	d, ok := v.(*starlark.Dict)
	if !ok {
		return nil, fmt.Errorf("mock %s: answer: want a dict, got %s", o.Name(), v.Type())
	}
	var (
		returns starlark.Value = starlark.None
		changed bool
		diff    string
		fails   starlark.Value = starlark.None
		message string
	)
	for _, kv := range d.Items() {
		k, _ := kv[0].(starlark.String)
		var ok bool
		switch k {
		case "returns":
			returns, ok = kv[1], true
		case "changed":
			var b starlark.Bool
			b, ok = kv[1].(starlark.Bool)
			changed = bool(b)
		case "diff":
			var s starlark.String
			s, ok = kv[1].(starlark.String)
			diff = string(s)
		case "fails":
			fails, ok = kv[1], true
		case "message":
			var s starlark.String
			s, ok = kv[1].(starlark.String)
			message = string(s)
		default:
			return nil, fmt.Errorf("mock %s: answer: unknown key %s (returns, changed, diff, fails, message)", o.Name(), kv[0])
		}
		if !ok {
			return nil, fmt.Errorf("mock %s: answer: %s: wrong type %s", o.Name(), k, kv[1].Type())
		}
	}
	rp, err := makeReply(o, returns, changed, diff, fails, message)
	if err != nil {
		return nil, fmt.Errorf("mock %s: answer: %w", o.Name(), err)
	}
	return &rp, nil
}

// readsProject tells the one operation a test runs for real when it has no
// mock: std's local.read, whose Check reads a file of the project and
// changes nothing.
func (o *Operation) readsProject() bool {
	return o.Plugin == "std" && o.Name() == "local.read"
}

// answer is what run returns in test mode.
func (rp *reply) answer() (*answer, error) {
	if rp.fails != "" {
		return nil, &OpError{Kind: rp.fails, Message: rp.message}
	}
	return &answer{changed: rp.changed, diff: rp.diff, out: rp.out}, nil
}

// callValue is a call as mock.calls and answer see it.
func callValue(host *Host, ep *Endpoint, in *Record, opt options) starlark.Value {
	h, e := starlark.Value(starlark.None), starlark.Value(starlark.None)
	if host != nil {
		h = starlark.String(host.h.Name)
	}
	if ep != nil {
		e = starlark.String(ep.name)
	}
	args := starlark.NewDict(len(in.values))
	for _, f := range in.typ.fields {
		_ = args.SetKey(starlark.String(f), in.values[f])
	}
	args.Freeze()
	become := starlark.Value(starlark.None)
	if opt.become != "" {
		become = starlark.String(opt.become)
	}
	options := starlark.NewDict(3)
	_ = options.SetKey(starlark.String("_become"), become)
	_ = options.SetKey(starlark.String("_name"), starlark.String(opt.name))
	_ = options.SetKey(starlark.String("_timeout"), starlark.String(opt.timeout.String()))
	options.Freeze()
	return attrs("call", map[string]starlark.Value{"host": h, "endpoint": e, "args": args, "options": options})
}

// record keeps a call of the operation name, for the test to look at.
func (r *runtime) record(name string, call starlark.Value) {
	r.mu.Lock()
	r.calls[name] = append(r.calls[name], call)
	r.mu.Unlock()
}

// builtinMockCalls is mock.calls(name): the calls of name so far, in the order
// they completed.
func builtinMockCalls(thr *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var name string
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &name); err != nil {
		return nil, err
	}
	r, err := testRuntime(thr, b.Name())
	if err != nil {
		return nil, err
	}
	if r.registry.Operation(name) == nil {
		return nil, fmt.Errorf("%s: no operation %s", b.Name(), name)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return starlark.NewList(slices.Clone(r.calls[name])), nil
}

// --- assert ---

// assertModule is the module assert of the test files.
func assertModule() *starlarkstruct.Module {
	return &starlarkstruct.Module{Name: "assert", Members: starlark.StringDict{
		"eq":       starlark.NewBuiltin("assert.eq", assertCompare(syntax.EQL, "got %s, want %s")),
		"ne":       starlark.NewBuiltin("assert.ne", assertCompare(syntax.NEQ, "got %s, want anything else")),
		"true":     starlark.NewBuiltin("assert.true", assertTrue),
		"contains": starlark.NewBuiltin("assert.contains", assertContains),
		"fails":    starlark.NewBuiltin("assert.fails", assertFails),
	}}
}

// failed is the error of an assertion: its name, what is wrong, and the
// message of the test if it gave one.
func failed(b *starlark.Builtin, msg, format string, args ...any) error {
	s := b.Name() + ": " + fmt.Sprintf(format, args...)
	if msg != "" {
		s += ": " + msg
	}
	return errors.New(s)
}

// assertCompare makes assert.eq and assert.ne. The format is the text of the
// failure: it has a place for each of the two values with eq, and for the
// value that was got with ne.
func assertCompare(op syntax.Token, format string) func(*starlark.Thread, *starlark.Builtin, starlark.Tuple, []starlark.Tuple) (starlark.Value, error) {
	return func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var (
			got, want starlark.Value
			msg       string
		)
		if err := starlark.UnpackArgs(b.Name(), args, kwargs, "got", &got, "want", &want, "msg?", &msg); err != nil {
			return nil, err
		}
		ok, err := starlark.Equal(got, want)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", b.Name(), err)
		}
		if ok != (op == syntax.EQL) {
			if op == syntax.EQL {
				return nil, failed(b, msg, format, got, want)
			}
			return nil, failed(b, msg, format, got)
		}
		return starlark.None, nil
	}
}

// assertTrue is assert.true(cond, msg).
func assertTrue(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var (
		cond starlark.Value
		msg  string
	)
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "cond", &cond, "msg?", &msg); err != nil {
		return nil, err
	}
	if !cond.Truth() {
		return nil, failed(b, msg, "got %s", cond)
	}
	return starlark.None, nil
}

// assertContains is assert.contains(container, item, msg): whatever "in"
// takes, so a key of a dict or a part of a string too.
func assertContains(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var (
		container, item starlark.Value
		msg             string
	)
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "container", &container, "item", &item, "msg?", &msg); err != nil {
		return nil, err
	}
	in, err := starlark.Binary(syntax.IN, item, container)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.Name(), err)
	}
	if !in.Truth() {
		return nil, failed(b, msg, "%s not in %s", item, container)
	}
	return starlark.None, nil
}

// assertFails is assert.fails(fn, match): it calls fn without arguments and
// wants an error whose message contains match.
func assertFails(thr *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var (
		fn    starlark.Callable
		match string
	)
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "fn", &fn, "match?", &match); err != nil {
		return nil, err
	}
	_, err := starlark.Call(thr, fn, nil, nil)
	if err == nil {
		return nil, failed(b, "", "%s did not fail", fn.Name())
	}
	if msg := errMessage(err); !strings.Contains(msg, match) {
		return nil, failed(b, "", "the error %q does not contain %q", msg, match)
	}
	return starlark.None, nil
}

// errMessage is an error without Starlark's backtrace.
func errMessage(err error) string {
	var ev *starlark.EvalError
	if errors.As(err, &ev) {
		return ev.Msg
	}
	return err.Error()
}

// TestNow is ctx.now in a test: tests are deterministic.
var TestNow = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

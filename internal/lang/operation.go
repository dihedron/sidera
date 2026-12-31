package lang

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
	"google.golang.org/protobuf/proto"

	"github.com/dihedron/sidera/internal/durability"
	"github.com/dihedron/sidera/internal/event"
	"github.com/dihedron/sidera/internal/sched"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

// resultType is the type name of an operation's Result (spec §4).
const resultType = "result"

// closeTimeout bounds how long closing an endpoint may hold the run's end.
const closeTimeout = 10 * time.Second

// The error kinds the engine gives; a plugin adds its own.
const (
	KindLost     = "lost"            // what a call began cannot be found again
	KindPlugin   = "plugin"          // the plugin failed, not the operation
	KindContract = "plugin_contract" // its answer breaks its own schema
	KindEndpoint = "endpoint_unreachable"
	KindSecret   = "secret"
)

// OpError is a failed operation.
type OpError = sched.OpError

// options are the engine's own arguments of a call (spec §6).
type options struct {
	timeout time.Duration
	become  string
	became  bool // _become was given
	name    string
	apply   bool // _check = False was given: never in a simulation
}

var userName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]{0,63}\$?$`)

// split takes the options out of the arguments of a call.
func (o *Operation) split(kwargs []starlark.Tuple) (options, map[string]starlark.Value, error) {
	opt := options{timeout: o.timeout}
	if o.Desc.GetRequiresBecome() {
		opt.become = "root"
	}
	given := map[string]starlark.Value{}
	for _, kv := range kwargs {
		k, v := string(kv[0].(starlark.String)), kv[1]
		if !strings.HasPrefix(k, "_") {
			given[k] = v
			continue
		}
		wrong := func(want string) error { return fmt.Errorf("%s: %s: want %s, got %s", o.Name(), k, want, v) }
		switch k {
		case "_timeout":
			s, ok := v.(starlark.String)
			if !ok {
				return opt, nil, wrong("a duration")
			}
			d, err := ParseDuration(string(s))
			if err != nil {
				return opt, nil, fmt.Errorf("%s: %s: %w", o.Name(), k, err)
			}
			opt.timeout = d
		case "_become":
			if o.Desc.GetKind() != pluginv1.OperationKind_OPERATION_KIND_TARGET {
				return opt, nil, fmt.Errorf("%s: _become is for operations on hosts", o.Name())
			}
			switch x := v.(type) {
			case starlark.Bool:
				if !bool(x) && o.Desc.GetRequiresBecome() {
					return opt, nil, fmt.Errorf("%s: the operation needs _become", o.Name())
				}
				opt.became, opt.become = true, ""
				if x {
					opt.become = "root"
				}
			case starlark.String:
				if !userName.MatchString(string(x)) {
					return opt, nil, wrong("a user name")
				}
				opt.became, opt.become = true, string(x)
			default:
				return opt, nil, wrong("True, False or a user name")
			}
		case "_name":
			s, ok := v.(starlark.String)
			if !ok {
				return opt, nil, wrong("a string")
			}
			opt.name = string(s)
		case "_check":
			b, ok := v.(starlark.Bool)
			if !ok {
				return opt, nil, wrong("True or False")
			}
			if b {
				return opt, nil, fmt.Errorf("%s: _check: check mode is not available yet", o.Name())
			}
			opt.apply = true
		default:
			return opt, nil, fmt.Errorf("%s: unknown option %s (_become, _check, _name, _timeout)", o.Name(), k)
		}
	}
	return opt, given, nil
}

// call is the builtin namespace.name(...) of spec §6: it validates the
// arguments, runs the operation through the scheduler and returns a Result.
func (o *Operation) call(thr *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	tk, ctx, err := taskOf(thr)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", o.Name(), err)
	}
	r := runtimeOf(thr)
	opt, given, err := o.split(kwargs)
	if err != nil {
		return nil, err
	}
	if opt.apply && r.checking() {
		return nil, fmt.Errorf("%s: _check = False asks for Apply, which a simulation never runs", o.Name())
	}
	var (
		host *Host
		ep   *Endpoint
		want string
	)
	switch o.Desc.GetKind() {
	case pluginv1.OperationKind_OPERATION_KIND_TARGET:
		want = "a host"
		if len(args) == 1 {
			host, _ = args[0].(*Host)
		}
	case pluginv1.OperationKind_OPERATION_KIND_API:
		want = "an endpoint"
		if len(args) == 1 {
			ep, _ = args[0].(*Endpoint)
		}
	}
	switch {
	case want == "" && len(args) > 0:
		return nil, fmt.Errorf("%s: arguments are given by name", o.Name())
	case want != "" && len(args) != 1:
		return nil, fmt.Errorf("%s: want %s and then arguments by name, got %d positional arguments", o.Name(), want, len(args))
	case want != "" && host == nil && ep == nil:
		return nil, fmt.Errorf("%s: want %s, got %s", o.Name(), want, args[0].Type())
	case ep != nil && (ep.op.Plugin != o.Plugin || ep.op.Desc.GetNamespace() != o.Desc.GetNamespace()):
		return nil, fmt.Errorf("%s: the endpoint was made by %s", o.Name(), ep.op.Name())
	}
	if host != nil && host.as != "" && !opt.became {
		opt.become = host.as
	}
	if err := r.moduleFiles(thr, o, given); err != nil {
		return nil, err
	}
	in, err := o.in.build(given, o.Name())
	if err != nil {
		return nil, err
	}
	mod, err := r.declared(thr, o, given)
	if err != nil {
		return nil, err
	}
	if o.Desc.GetKind() == pluginv1.OperationKind_OPERATION_KIND_CONNECT {
		name := opt.name
		if name == "" {
			name = o.Desc.GetNamespace()
		}
		return &Endpoint{op: o, name: name, id: fmt.Sprintf("%s-%d", o.Desc.GetNamespace(), r.lastEndpoint.Add(1)), in: in}, nil
	}

	if r.checking() {
		if err := r.errTrapped(callSite(thr)); err != nil {
			return nil, fmt.Errorf("%s: %w", o.Name(), err)
		}
	}
	scope := Scope{TaskID: tk.ID(), Op: o.Name(), Become: opt.become, Key: r.callKey(tk.Next())}
	if host != nil {
		scope.Host = host.h
	}
	var rp *reply
	if r.testing() {
		if rp, err = r.replyTo(ctx, thr, o, callValue(host, ep, in, opt)); err != nil {
			return nil, err
		}
	}
	ev := opEvents{o: o, r: r, task: scope.TaskID, host: host, ep: ep, label: opt.name}
	if ev.args, err = FromStarlark(in, MaskSecrets); err != nil {
		return nil, fmt.Errorf("%s%w", o.Name(), prefixed(err))
	}
	ran := false
	found, _ := in.values[o.Desc.GetFoundAgain()].(starlark.Bool)
	if found {
		scope.Again = tk.Again()
	}
	v, err := tk.Op(ctx, sched.Call{
		Host: scope.Host, Op: o.Name(), Shared: o.Desc.GetHostConcurrent(), Timeout: opt.timeout,
		Site: callSite(thr), Once: o.Desc.GetEffect() == pluginv1.Effect_EFFECT_ACTS, Found: bool(found), Codec: answerCodec{o, r},
	}, func(ctx context.Context) (any, error) {
		ran = true
		a, err := o.step(ctx, r, scope, ev, in, rp, mod)
		var oe *OpError
		if scope.Again && errors.As(err, &oe) && oe.Kind == KindLost {
			err = errors.Join(durability.ErrInDoubt, err)
		}
		return a, err
	})
	if r.testing() {
		r.record(o.Name(), callValue(host, ep, in, opt))
	}
	a, _ := v.(*answer)
	if d, ok := o.provider.(Deferrer); ok && !ran && a != nil && len(a.atEnd) > 0 {
		if err := d.Defer(scope, a.atEnd); err != nil {
			return nil, fmt.Errorf("%s: %w", o.Name(), err)
		}
	}
	if !ran && (err == nil || !errors.Is(err, sched.ErrStopped)) {
		ev.replayed(a, err)
	}
	if err != nil {
		return nil, err
	}
	return a.value(o, host), nil
}

// answer is what an operation did.
type answer struct {
	changed bool
	diff    string
	out     *Record
	took    time.Duration
	atEnd   [][]byte // what it left for the end of the run
	// check mode: a call that was not sent, why, and the Unknowns it got
	skipped bool
	reason  string   // would_run, inputs_unknown, host_unknown, preflight
	unknown []string // the inputs that were Unknown
	origins []string
}

// value is the Result of spec §4.
func (a *answer) value(o *Operation, host *Host) starlark.Value {
	hostValue := starlark.Value(starlark.None)
	if host != nil {
		hostValue = host
	}
	return attrs(resultType, map[string]starlark.Value{
		"ok":       starlark.True,
		"changed":  starlark.Bool(a.changed),
		"skipped":  starlark.Bool(a.skipped),
		"out":      a.out,
		"diff":     starlark.String(a.diff),
		"error":    starlark.None,
		"duration": starlark.String(a.took.Round(time.Millisecond).String()),
		"host":     hostValue,
		"op":       starlark.String(o.Name()),
	})
}

// opEvents are the events of one call.
type opEvents struct {
	o     *Operation
	r     *runtime
	task  string
	host  *Host
	ep    *Endpoint
	label string
	args  any
}

// hostName is the host in the events of the call; "-" for an operation that
// has none.
func (e opEvents) hostName() string {
	if e.host == nil {
		return "-"
	}
	return e.host.h.Name
}

// emit adds to m what every event of the call says (the operation, its host
// and its plugin, the label and the endpoint if it has them) and sends it.
func (e opEvents) emit(typ event.Type, m map[string]any) {
	m["op"], m["host"], m["plugin"] = e.o.Name(), e.hostName(), e.o.Plugin
	if e.label != "" {
		m["name"] = e.label
	}
	if e.ep != nil {
		m["endpoint"] = e.ep.name
	}
	e.r.emit(e.task, typ, m)
}

func (e opEvents) start() { e.emit(event.OpStart, map[string]any{"args": e.r.describe(e.args)}) }

// ok is the op.end of an answer.
func (e opEvents) ok(a *answer) map[string]any {
	end := map[string]any{"ok": true, "duration_ms": a.took.Milliseconds(), "changed": a.changed, "skipped": a.skipped}
	if a.reason != "" {
		end["reason"] = a.reason
	}
	if len(a.unknown) > 0 {
		end["unknown"] = a.unknown
	}
	if len(a.origins) > 0 {
		end["origins"] = a.origins
	}
	if a.diff != "" {
		end["diff"] = a.diff
	}
	out, err := FromStarlark(a.out, MaskSecrets)
	if err != nil {
		end["out"] = e.r.describeText(a.out.String())
	} else {
		end["out"] = e.r.describe(out)
	}
	return end
}

// replayed reports a call whose recorded outcome a resumed run used again.
func (e opEvents) replayed(a *answer, err error) {
	var end map[string]any
	if err != nil {
		var kind string
		var te *sched.TimeoutError
		var oe *OpError
		switch {
		case errors.As(err, &te):
			kind = te.Kind()
		case errors.As(err, &oe):
			kind = oe.Kind
		default:
			return // the call never ran, now or then
		}
		end = map[string]any{"ok": false, "error": err.Error(), "error_kind": kind}
	} else {
		end = e.ok(a)
	}
	end["replayed"] = true
	if e.host != nil && e.r.replayed != nil {
		e.r.replayed(e.host.h)
	}
	e.start()
	e.emit(event.OpEnd, end)
}

// step runs the operation between its two events.
func (o *Operation) step(ctx context.Context, r *runtime, scope Scope, ev opEvents, in *Record, rp *reply, mod string) (*answer, error) {
	ev.start()
	start := time.Now()
	a, err := o.run(ctx, r, scope, ev.ep, in, rp, mod)
	took := time.Since(start)
	if err != nil {
		end := map[string]any{"ok": false, "duration_ms": took.Milliseconds()}
		kind := "error"
		var oe *OpError
		if errors.As(err, &oe) {
			oe.Host = strings.TrimPrefix(ev.hostName(), "-")
			oe.Op = o.Name()
			kind = oe.Kind
		}
		switch {
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			kind, end["state_unknown"] = "timeout", true
		case ctx.Err() != nil:
			kind, end["state_unknown"] = "cancelled", true
		}
		end["error"], end["error_kind"] = err.Error(), kind
		ev.emit(event.OpEnd, end)
		return nil, err
	}
	a.took = took
	// shortcut: a call that fails leaves its scriptlets unrecorded, so a
	// resumed run does not run them; record them when an operation needs it
	if d, ok := o.provider.(Deferrer); ok {
		if a.atEnd, err = d.Deferred(scope.TaskID); err != nil {
			return nil, err
		}
	}
	ev.emit(event.OpEnd, ev.ok(a))
	return a, nil
}

// answerCodec records the answers of an operation. Secrets are recorded too:
// a store seals what it keeps.
type answerCodec struct {
	o *Operation
	r *runtime
}

type answerRecord struct {
	Changed bool              `json:"changed,omitempty"`
	Diff    string            `json:"diff,omitempty"`
	Took    time.Duration     `json:"took,omitempty"`
	Out     []byte            `json:"out,omitempty"` // a pluginv1.Map
	Secrets map[string][]byte `json:"secrets,omitempty"`
	AtEnd   [][]byte          `json:"at_end,omitempty"`
}

// Encode writes an answer for the state store. The secrets are kept apart
// from the output, by the place they have in it. The store seals the whole
// record.
func (c answerCodec) Encode(v any) ([]byte, error) {
	a := v.(*answer)
	refs := map[string]*Secret{}
	m, err := wireRecord(a.out, "", refs)
	if err != nil {
		return nil, err
	}
	rec := answerRecord{Changed: a.changed, Diff: a.diff, Took: a.took, AtEnd: a.atEnd}
	if len(refs) > 0 {
		rec.Secrets = make(map[string][]byte, len(refs))
	}
	for at, s := range refs {
		if s.value == nil {
			return nil, fmt.Errorf("%s: a secret without its value", at)
		}
		rec.Secrets[at] = s.value
	}
	if rec.Out, err = proto.Marshal(m); err != nil {
		return nil, err
	}
	return json.Marshal(rec)
}

// Decode is the reverse of Encode. The secrets go to the redactor before
// anything else can show them.
func (c answerCodec) Decode(b []byte) (any, error) {
	var rec answerRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		return nil, err
	}
	var m pluginv1.Map
	if err := proto.Unmarshal(rec.Out, &m); err != nil {
		return nil, err
	}
	for _, v := range rec.Secrets {
		c.r.hide(v)
	}
	out, err := unwireRecord(c.o.out, &m, rec.Secrets)
	if err != nil {
		return nil, err
	}
	return &answer{changed: rec.Changed, diff: rec.Diff, took: rec.Took, out: out, atEnd: rec.AtEnd}, nil
}

// run is the lifecycle of spec §6: resolve the secrets, check, apply if a
// change is due, validate the output. In test mode, rp is the answer.
func (o *Operation) run(ctx context.Context, r *runtime, scope Scope, ep *Endpoint, in *Record, rp *reply, mod string) (*answer, error) {
	if r.testing() {
		// the one way past the plugins: never to them
		if ep != nil {
			r.mu.Lock()
			m := r.mocks[ep.op.Name()]
			r.mu.Unlock()
			if m != nil && m.fails != "" {
				return nil, &OpError{Kind: KindEndpoint, Message: fmt.Sprintf("endpoint %s: %s", ep.name, m.message)}
			}
		}
		switch {
		case rp != nil:
			return rp.answer()
		case !o.readsProject():
			return nil, &OpError{Kind: "internal", Message: "test mode without a mock"}
		}
	}
	if r.checking() {
		if a := o.unpredictable(r, scope, ep, in); a != nil {
			return a, nil
		}
	}
	if err := r.needs(ctx, mod, scope); err != nil {
		return nil, err
	}
	args, secrets, err := r.arguments(ctx, in)
	if err != nil {
		return nil, err
	}
	req := &pluginv1.CallRequest{Operation: o.Name(), Args: args, Secrets: secrets, Key: scope.Key, Again: scope.Again}
	if scope.Host != nil {
		req.Host = scope.Host.Name
	}
	if ep != nil {
		if err := ep.open(ctx, r); err != nil {
			return nil, err
		}
		req.EndpointId = ep.id
	}
	call := func(apply bool) (*pluginv1.CallResponse, error) {
		if apply && r.checking() {
			// the one way to a change: never in check mode
			return nil, &OpError{Kind: "internal", Message: "check mode reached Apply"}
		}
		if r.testing() && (apply || !o.readsProject()) {
			return nil, &OpError{Kind: "internal", Message: "test mode reached a plugin"}
		}
		resp, err := o.provider.Call(ctx, scope, apply, req)
		if err != nil {
			return nil, &OpError{Kind: KindPlugin, Message: fmt.Sprintf("plugin %s: %v", o.Plugin, err)}
		}
		for _, v := range resp.GetSecrets() {
			r.hide(v)
		}
		if e := resp.GetError(); e != nil {
			kind := e.GetKind()
			if !identifier(kind) {
				kind = "error"
			}
			return nil, &OpError{Kind: kind, Message: e.GetMessage()}
		}
		return resp, nil
	}
	if r.checking() {
		return o.predict(r, scope, ep, call)
	}
	a := &answer{changed: true}
	var resp *pluginv1.CallResponse
	if o.Desc.GetEffect() != pluginv1.Effect_EFFECT_ACTS && !o.Desc.GetFusedCheck() {
		if resp, err = call(false); err != nil {
			return nil, err
		}
		if err := o.keeps(resp); err != nil {
			return nil, err
		}
		a.changed, a.diff = resp.GetChanged(), resp.GetDiff()
		req.Plan = resp
	}
	if a.changed {
		if resp, err = call(true); err != nil {
			return nil, err
		}
		if o.Desc.GetFusedCheck() {
			a.changed = resp.GetChanged()
		}
		if d := resp.GetDiff(); d != "" {
			a.diff = d
		}
	}
	if a.out, err = unwireRecord(o.out, resp.GetOutput(), resp.GetSecrets()); err != nil {
		return nil, &OpError{Kind: KindContract, Message: fmt.Sprintf("plugin %s broke its contract: output: %v", o.Plugin, err)}
	}
	return a, nil
}

// arguments converts a validated record for a plugin, with its secrets
// resolved: a plugin never sees a reference.
func (r *runtime) arguments(ctx context.Context, in *Record) (*pluginv1.Map, map[string][]byte, error) {
	refs := map[string]*Secret{}
	m, err := wireRecord(in, "", refs)
	if err != nil {
		return nil, nil, err
	}
	values := make(map[string][]byte, len(refs))
	for at, s := range refs {
		if values[at], err = r.reveal(ctx, s); err != nil {
			return nil, nil, &OpError{Kind: KindSecret, Message: fmt.Sprintf("%s: %v", at, err)}
		}
	}
	return m, values, nil
}

// Endpoint is a connection to an API (spec §6), opened by the first
// operation on it. It shows its plugin and name only.
type Endpoint struct {
	op   *Operation
	name string
	id   string
	in   *Record

	mu      sync.Mutex
	opened  bool
	attempt *attempt // the Connect in flight
}

type attempt struct {
	done chan struct{}
	err  error
}

var (
	_ starlark.HasAttrs   = (*Endpoint)(nil)
	_ starlark.Comparable = (*Endpoint)(nil)
)

func (e *Endpoint) String() string        { return fmt.Sprintf("endpoint(%q)", e.name) }
func (e *Endpoint) Type() string          { return "endpoint" }
func (e *Endpoint) Freeze()               {}
func (e *Endpoint) Truth() starlark.Bool  { return true }
func (e *Endpoint) Hash() (uint32, error) { return 0, errors.New("an endpoint cannot be hashed") }
func (e *Endpoint) AttrNames() []string   { return []string{"name", "plugin"} }

// Attr gives a course the name and the plugin of the endpoint, and nothing of
// what it was opened with.
func (e *Endpoint) Attr(name string) (starlark.Value, error) {
	switch name {
	case "name":
		return starlark.String(e.name), nil
	case "plugin":
		return starlark.String(e.op.Plugin), nil
	}
	return nil, nil
}

// CompareSameType refuses: endpoints have no order and no equality.
func (e *Endpoint) CompareSameType(syntax.Token, starlark.Value, int) (bool, error) {
	return false, errors.New("endpoints cannot be compared")
}

// open connects the endpoint unless it is connected. Calls that arrive
// while one is connecting wait for it and share its outcome; after a
// failure, the next call tries again.
func (e *Endpoint) open(ctx context.Context, r *runtime) error {
	e.mu.Lock()
	if e.opened {
		e.mu.Unlock()
		return nil
	}
	if a := e.attempt; a != nil {
		e.mu.Unlock()
		select {
		case <-a.done:
			return a.err
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
	a := &attempt{done: make(chan struct{})}
	e.attempt = a
	e.mu.Unlock()

	if err := e.connect(ctx, r); err != nil {
		a.err = &OpError{Kind: KindEndpoint, Message: fmt.Sprintf("endpoint %s: %v", e.name, err)}
	} else {
		r.mu.Lock()
		r.endpoints = append(r.endpoints, e)
		r.mu.Unlock()
	}
	e.mu.Lock()
	e.opened, e.attempt = a.err == nil, nil
	e.mu.Unlock()
	close(a.done)
	return a.err
}

// connect has the plugin open the endpoint; the secrets among the arguments
// are read here.
func (e *Endpoint) connect(ctx context.Context, r *runtime) error {
	config, secrets, err := r.arguments(ctx, e.in)
	if err != nil {
		return err
	}
	return e.op.provider.Connect(ctx, &pluginv1.ConnectRequest{Namespace: e.op.Desc.GetNamespace(), EndpointId: e.id, Config: config, Secrets: secrets})
}

// closeEndpoints ends the sessions of a run, whatever ended the run.
func (r *runtime) closeEndpoints(ctx context.Context) {
	r.mu.Lock()
	open := slices.Clone(r.endpoints)
	r.mu.Unlock()
	if len(open) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeTimeout)
	defer cancel()
	for _, e := range open {
		if err := e.op.provider.Disconnect(ctx, e.id); err != nil {
			r.emit("", event.Warn, map[string]any{"msg": "cannot close endpoint", "endpoint": e.name, "error": err.Error()})
		}
	}
}

// target names where a call goes, for the origins of its Unknowns.
func (o *Operation) target(scope Scope, ep *Endpoint) string {
	switch {
	case scope.Host != nil:
		return o.Name() + "(" + scope.Host.Name + ")"
	case ep != nil:
		return o.Name() + "(" + ep.name + ")"
	}
	return o.Name() + "()"
}

// unknownOut is an output whose fields are all Unknown, or those of only.
func (o *Operation) unknownOut(r *runtime, scope Scope, ep *Endpoint, known map[string]starlark.Value, only func(string) bool) (*Record, error) {
	given := map[string]starlark.Value{}
	for k, v := range known {
		given[k] = v
	}
	for _, f := range o.out.fields {
		if only == nil || only(f) {
			given[f] = r.unknown(o.target(scope, ep) + ".out." + f)
		}
	}
	return o.out.build(given, o.out.name)
}

// unpredictable is the answer of a call that cannot be sent in check mode:
// its host or one of its inputs is Unknown, or it is not idempotent and has
// no Check. Nil: it can be checked.
func (o *Operation) unpredictable(r *runtime, scope Scope, ep *Endpoint, in *Record) *answer {
	a := &answer{skipped: true}
	if scope.Host != nil {
		if origin := r.unknownHost(scope.Host); origin != "" {
			a.reason, a.origins = "host_unknown", []string{origin}
		}
	}
	if a.reason == "" {
		for _, f := range in.typ.fields {
			if origins := r.unknownsIn(in.values[f]); len(origins) > 0 {
				a.unknown = append(a.unknown, f)
				for _, x := range origins {
					if !slices.Contains(a.origins, x) {
						a.origins = append(a.origins, x)
					}
				}
			}
		}
		if len(a.unknown) > 0 {
			a.reason = "inputs_unknown"
		}
	}
	if a.reason == "" && o.Desc.GetEffect() == pluginv1.Effect_EFFECT_ACTS {
		// it would always change: Apply is the only thing it has
		a.reason, a.changed = "would_run", true
	}
	if a.reason == "" {
		return nil
	}
	out, err := o.unknownOut(r, scope, ep, nil, nil)
	if err != nil {
		// an output schema that takes no Unknown is the engine's bug
		out = &Record{typ: o.out, values: map[string]starlark.Value{}}
	}
	a.out = out
	return a
}

// preflightKinds are the errors of spec §6 that check mode only warns about:
// an earlier step of the course may be what provides the missing thing.
var preflightKinds = []string{"permission", "missing_tool", "precondition"}

// keeps holds an operation that reads to its mark: it finds no change.
func (o *Operation) keeps(found *pluginv1.CallResponse) error {
	if o.Desc.GetEffect() == pluginv1.Effect_EFFECT_READS && found.GetChanged() {
		return &OpError{Kind: KindContract, Message: fmt.Sprintf("plugin %s broke its contract: %s says that it reads, and reports a change", o.Plugin, o.Name())}
	}
	return nil
}

// predict is a call in check mode: Check only. When a change is due, the
// outputs known after apply only are Unknown.
func (o *Operation) predict(r *runtime, scope Scope, ep *Endpoint, call func(bool) (*pluginv1.CallResponse, error)) (*answer, error) {
	resp, err := call(false)
	var oe *OpError
	if errors.As(err, &oe) && slices.Contains(preflightKinds, oe.Kind) {
		out, uerr := o.unknownOut(r, scope, ep, nil, nil)
		if uerr != nil {
			return nil, uerr
		}
		r.emit(scope.TaskID, event.Warn, map[string]any{"msg": oe.Message, "op": o.Name(), "host": scopeHost(scope), "kind": oe.Kind})
		return &answer{skipped: true, reason: "preflight", out: out}, nil
	}
	if err != nil {
		return nil, err
	}
	if err := o.keeps(resp); err != nil {
		return nil, err
	}
	a := &answer{changed: resp.GetChanged(), diff: resp.GetDiff()}
	v, err := unwire(&Type{kind: "record", record: o.out}, &pluginv1.Value{Kind: &pluginv1.Value_Map{Map: resp.GetOutput()}}, "", resp.GetSecrets(), o.out.name, 0)
	if err != nil {
		return nil, &OpError{Kind: KindContract, Message: fmt.Sprintf("plugin %s broke its contract: output: %v", o.Plugin, err)}
	}
	known, _ := fieldsOf(v)
	only := func(string) bool { return false }
	if a.changed {
		later := map[string]bool{}
		for _, f := range o.Desc.GetOutput().GetFields() {
			later[f.GetName()] = f.GetKnownAfterApply()
		}
		only = func(f string) bool { return later[f] }
	}
	for f := range known {
		if only(f) {
			delete(known, f)
		}
	}
	if a.out, err = o.unknownOut(r, scope, ep, known, only); err != nil {
		return nil, &OpError{Kind: KindContract, Message: fmt.Sprintf("plugin %s broke its contract: output: %v", o.Plugin, err)}
	}
	return a, nil
}

// scopeHost is the name of the host of s, or "-" where there is none.
func scopeHost(s Scope) string {
	if s.Host == nil {
		return "-"
	}
	return s.Host.Name
}

// moduleFiles rewrites the project_file inputs of a call made in a module
// from Git to paths in its tree (.specs/sidera-git-modules.md §3).
func (r *runtime) moduleFiles(thr *starlark.Thread, o *Operation, given map[string]starlark.Value) error {
	if r.moduleDir == nil || len(o.files) == 0 {
		return nil
	}
	pos, ok := callerPos(thr)
	if !ok {
		return nil
	}
	dir, ok := r.moduleDir(pos.Filename())
	if !ok {
		return nil
	}
	for _, k := range o.files {
		s, ok := given[k].(starlark.String)
		if !ok {
			continue
		}
		if err := CheckGitPath(string(s)); err != nil {
			return fmt.Errorf("%s: %s: a module's files are paths in its own tree: %w", o.Name(), k, err)
		}
		given[k] = starlark.String(path.Join(dir, string(s)))
	}
	return nil
}

// callSite is where the program called the builtin running on thr.
func callSite(thr *starlark.Thread) string {
	if thr.CallStackDepth() < 2 {
		return "the course's end"
	}
	return thr.CallFrame(1).Pos.String()
}

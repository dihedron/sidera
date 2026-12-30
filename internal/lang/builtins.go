package lang

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.starlark.net/lib/json"
	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
	yaml "go.yaml.in/yaml/v3"

	"github.com/dihedron/sidera/internal/event"
	"github.com/dihedron/sidera/internal/fleet"
	"github.com/dihedron/sidera/internal/sched"
	"github.com/dihedron/sidera/internal/secret"
)

// Limits of the data builtins.
const (
	MaxRetries      = 100
	MaxTemplateSize = 1 << 20
	MaxYAMLSize     = 4 << 20
)

// errFail marks the errors raised by fail().
var errFail = errors.New("fail")

type failError struct{ msg string }

func (e *failError) Error() string        { return e.msg }
func (e *failError) Is(target error) bool { return target == errFail }

// programBuiltins are the predeclared names of program modules (spec §3).
// Operations are not among them: they come from load("@op//...").
func programBuiltins() starlark.StringDict {
	return starlark.StringDict{
		"struct":   starlark.NewBuiltin("struct", starlarkstruct.Make),
		"record":   starlark.NewBuiltin("record", builtinRecord),
		"json":     json.Module,
		"yaml":     &starlarkstruct.Module{Name: "yaml", Members: starlark.StringDict{"decode": starlark.NewBuiltin("yaml.decode", yamlDecode), "encode": starlark.NewBuiltin("yaml.encode", yamlEncode)}},
		"re":       reModule(),
		"format":   formatModule(),
		"template": &starlarkstruct.Module{Name: "template", Members: starlark.StringDict{"render": starlark.NewBuiltin("template.render", templateRender)}},
		"fail":     starlark.NewBuiltin("fail", builtinFail),
		"is_known": starlark.NewBuiltin("is_known", builtinIsKnown),
		"assert_":  starlark.NewBuiltin("assert_", builtinAssert),
		"log":      logModule(),
		"secret":   starlark.NewBuiltin("secret", builtinSecret),
		"params":   starlark.NewBuiltin("params", builtinParams),
		"tools":    starlark.NewBuiltin("tools", builtinTools),
		"requires": starlark.NewBuiltin("requires", builtinRequires),
		"provides": starlark.NewBuiltin("provides", builtinProvides),
		"param":    paramModule(),
		"approve":  starlark.NewBuiltin("approve", builtinApprove),
		"attempt":  starlark.NewBuiltin("attempt", builtinAttempt),
		"retry":    starlark.NewBuiltin("retry", builtinRetry),
		"wait_for": starlark.NewBuiltin("wait_for", builtinWaitFor),
		"parallel": starlark.NewBuiltin("parallel", builtinParallel),
		"serial":   starlark.NewBuiltin("serial", builtinSerial),
		"spawn":    starlark.NewBuiltin("spawn", builtinSpawn),
		"join":     starlark.NewBuiltin("join", builtinJoin),
		"host":     starlark.NewBuiltin("host", builtinRuntimeHost),
		"hostset":  starlark.NewBuiltin("hostset", builtinHostSet),
	}
}

// builtinFail is fail(msg): it ends the task with the message of the course.
func builtinFail(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var msg string
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &msg); err != nil {
		return nil, err
	}
	return nil, &failError{msg: msg}
}

// builtinAssert is assert_(cond, msg): it fails as fail does when cond is
// false. The name leaves assert to the module of the test files.
func builtinAssert(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var (
		cond starlark.Value
		msg  = "assertion failed"
	)
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "cond", &cond, "msg?", &msg); err != nil {
		return nil, err
	}
	if !cond.Truth() {
		return nil, &failError{msg: msg}
	}
	return starlark.None, nil
}

// logStyles are the styles a message may name (.specs/sidera-course-text.md §4.2).
var logStyles = []string{"ok", "warn", "error", "em"}

// logModule is the module log: debug, info and warn, each with a message and
// the fields the course names. The message goes out as an event, with the
// place of the call. A secret among the fields is masked, and a value that
// has no plain form is given as its text, since a log line never fails for
// what it shows.
func logModule() *starlarkstruct.Module {
	members := starlark.StringDict{}
	for _, level := range []string{"debug", "info", "warn"} {
		members[level] = starlark.NewBuiltin("log."+level, func(thr *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			var msg string
			if err := starlark.UnpackPositionalArgs(b.Name(), args, nil, 1, &msg); err != nil {
				return nil, err
			}
			attrs := map[string]any{"level": level, "msg": msg, "site": site(thr, 1)}
			for _, kv := range kwargs {
				k := string(kv[0].(starlark.String))
				if k == "style" {
					s, ok := kv[1].(starlark.String)
					if !ok {
						return nil, fmt.Errorf("%s: style: got %s, want string", b.Name(), kv[1].Type())
					}
					if !slices.Contains(logStyles, string(s)) {
						return nil, fmt.Errorf("%s: style %s is not one of %s", b.Name(), s, strings.Join(logStyles, ", "))
					}
					attrs[k] = string(s)
					continue
				}
				if k == "level" || k == "msg" || k == "site" {
					return nil, fmt.Errorf("%s: field %q is reserved", b.Name(), k)
				}
				v, err := FromStarlark(kv[1], MaskSecrets)
				if err != nil {
					v = kv[1].String()
				}
				attrs[k] = v
			}
			typ := event.Log
			if level == "warn" {
				typ = event.Warn
			}
			if r := runtimeOf(thr); r != nil {
				r.emit(taskID(thr), typ, attrs)
			}
			return starlark.None, nil
		})
	}
	return &starlarkstruct.Module{Name: "log", Members: members}
}

// builtinSecret is secret(ref): a reference to a secret, which is read only
// when an operation needs the value.
func builtinSecret(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var ref string
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &ref); err != nil {
		return nil, err
	}
	r, err := secret.Parse(ref)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.Name(), err)
	}
	return &Secret{ref: r}, nil
}

// yamlDecode is yaml.decode(text). It takes the plain part of YAML only: see
// yamlValue.
func yamlDecode(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var s string
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &s); err != nil {
		return nil, err
	}
	v, err := DecodeYAML([]byte(s))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.Name(), err)
	}
	return ToStarlark(v)
}

// DecodeYAML reads one YAML document into plain data. Anchors, aliases and
// custom tags are refused; mapping keys must be strings.
func DecodeYAML(src []byte) (any, error) {
	if len(src) > MaxYAMLSize {
		return nil, fmt.Errorf("document larger than %d bytes", MaxYAMLSize)
	}
	dec := yaml.NewDecoder(bytes.NewReader(src))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if err.Error() == "EOF" {
			return nil, nil
		}
		return nil, err
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); err == nil {
		return nil, errors.New("more than one document")
	}
	return yamlValue(&doc, 0)
}

// yamlValue turns a node of YAML into a plain value. It refuses what could
// surprise a reader or exhaust the memory: anchors and aliases, tags other
// than those of plain values, keys that are not strings or are repeated,
// numbers that are not finite, and nesting deeper than maxDepth.
func yamlValue(n *yaml.Node, depth int) (any, error) {
	if depth > maxDepth {
		return nil, fmt.Errorf("line %d: nested deeper than %d", n.Line, maxDepth)
	}
	if n.Anchor != "" || n.Kind == yaml.AliasNode {
		return nil, fmt.Errorf("line %d: anchors and aliases are not allowed", n.Line)
	}
	switch n.Kind {
	case yaml.DocumentNode:
		if len(n.Content) == 0 {
			return nil, nil
		}
		return yamlValue(n.Content[0], depth+1)
	case yaml.SequenceNode:
		out := make([]any, len(n.Content))
		for i, c := range n.Content {
			v, err := yamlValue(c, depth+1)
			if err != nil {
				return nil, err
			}
			out[i] = v
		}
		return out, nil
	case yaml.MappingNode:
		out := make(map[string]any, len(n.Content)/2)
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Kind != yaml.ScalarNode || k.Tag != "!!str" {
				return nil, fmt.Errorf("line %d: mapping keys must be strings", k.Line)
			}
			if _, dup := out[k.Value]; dup {
				return nil, fmt.Errorf("line %d: key %q repeated", k.Line, k.Value)
			}
			v, err := yamlValue(n.Content[i+1], depth+1)
			if err != nil {
				return nil, err
			}
			out[k.Value] = v
		}
		return out, nil
	case yaml.ScalarNode:
		switch n.Tag {
		case "!!str":
			return n.Value, nil
		case "!!null":
			return nil, nil
		case "!!bool":
			var b bool
			if err := n.Decode(&b); err != nil {
				return nil, err
			}
			return b, nil
		case "!!int":
			var i int64
			if err := n.Decode(&i); err != nil {
				return nil, fmt.Errorf("line %d: %w", n.Line, err)
			}
			return i, nil
		case "!!float":
			var f float64
			if err := n.Decode(&f); err != nil {
				return nil, err
			}
			if math.IsNaN(f) || math.IsInf(f, 0) {
				return nil, fmt.Errorf("line %d: %s is not a plain number", n.Line, n.Value)
			}
			return f, nil
		}
	}
	return nil, fmt.Errorf("line %d: tag %s is not allowed", n.Line, n.Tag)
}

type capped struct {
	bytes.Buffer
	max int
}

// Write fails once the text would be larger than the limit, so that the one
// who writes stops there.
func (c *capped) Write(p []byte) (int, error) {
	if c.Len()+len(p) > c.max {
		return 0, fmt.Errorf("output larger than %d bytes", c.max)
	}
	return c.Buffer.Write(p)
}

// withSecrets copies plain data with each *Secret replaced by what f gives,
// and says whether there was one. An error of f stops it, as the value.
func withSecrets(v any, f func(*Secret) (any, error)) (any, bool) {
	switch x := v.(type) {
	case *Secret:
		r, err := f(x)
		if err != nil {
			return err, true
		}
		return r, true
	case []any:
		out, held := make([]any, len(x)), false
		for i, e := range x {
			var h bool
			if out[i], h = withSecrets(e, f); h {
				held = true
			}
		}
		return out, held
	case map[string]any:
		out, held := make(map[string]any, len(x)), false
		for k, e := range x {
			var h bool
			if out[k], h = withSecrets(e, f); h {
				held = true
			}
		}
		return out, held
	}
	return v, false
}

// builtinAttempt is attempt(fn, *args, **kwargs): runs fn and returns an
// Outcome instead of raising. An exhausted step budget or a cancelled run
// still raises.
func builtinAttempt(thr *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if len(args) == 0 {
		return nil, fmt.Errorf("%s: missing function", b.Name())
	}
	fn, ok := args[0].(starlark.Callable)
	if !ok {
		return nil, fmt.Errorf("%s: want a function, got %s", b.Name(), args[0].Type())
	}
	v, err := starlark.Call(thr, fn, args[1:], kwargs)
	if err != nil {
		if stop := interrupted(thr); stop != nil {
			return nil, err
		}
		return outcome(nil, err), nil
	}
	return outcome(v, nil), nil
}

// builtinRetry is retry(fn, attempts=3, delay="1s", backoff=1.0): calls fn
// until it returns, at most attempts times, waiting delay (multiplied by
// backoff after each failure) in between.
func builtinRetry(thr *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var (
		fn       starlark.Callable
		attempts = 3
		delay    = "1s"
		backoff  = 1.0
	)
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "fn", &fn, "attempts?", &attempts, "delay?", &delay, "backoff?", &backoff); err != nil {
		return nil, err
	}
	if attempts < 1 || attempts > MaxRetries {
		return nil, fmt.Errorf("%s: attempts %d out of range (1 to %d)", b.Name(), attempts, MaxRetries)
	}
	if backoff < 1 || backoff > 10 {
		return nil, fmt.Errorf("%s: backoff %g out of range (1 to 10)", b.Name(), backoff)
	}
	d, err := ParseDuration(delay)
	if err != nil {
		return nil, fmt.Errorf("%s: delay: %w", b.Name(), err)
	}
	tk, ctx, err := taskOf(thr)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.Name(), err)
	}
	var last error
	for i := range attempts {
		if i > 0 {
			pause := d
			if _, err := tk.Record(ctx, sched.Call{Op: b.Name(), Site: callSite(thr)}, func(ctx context.Context) (any, error) {
				return nil, runtimeOf(thr).sleep(ctx, pause)
			}); err != nil {
				return nil, fmt.Errorf("%s: %w", b.Name(), err)
			}
			d = min(time.Duration(float64(d)*backoff), time.Hour)
		}
		v, err := starlark.Call(thr, fn, nil, nil)
		if err == nil {
			return v, nil
		}
		if stop := interrupted(thr); stop != nil {
			return nil, err
		}
		last = err
	}
	return nil, fmt.Errorf("%s: %d attempts failed, the last with: %w", b.Name(), attempts, last)
}

// Condition is what wait_for waits for on a host, beyond an SSH login.
type Condition struct {
	Kind  string // ssh, login, port, path or regex
	Port  int
	Path  string
	Regex *regexp.Regexp // in the last 1 MiB of the file Path
}

// String says what is waited for, as the events have it.
func (c Condition) String() string {
	switch c.Kind {
	case "port":
		return fmt.Sprintf("port %d", c.Port)
	case "path":
		return "path " + c.Path
	case "regex":
		return fmt.Sprintf("%s in %s", strings.TrimPrefix(c.Regex.String(), "(?m)"), c.Path)
	}
	return c.Kind
}

// condition checks the arguments of wait_for.
func condition(kind string, port int, path, regex string) (Condition, error) {
	c := Condition{Kind: kind, Port: port, Path: path}
	wants := map[string][3]bool{"ssh": {}, "login": {}, "port": {true}, "path": {false, true}, "regex": {false, true, true}}
	want, ok := wants[kind]
	if !ok {
		return c, fmt.Errorf("unknown condition %q (ssh, login, port, path, regex)", kind)
	}
	if want != [3]bool{port != 0, path != "", regex != ""} {
		return c, fmt.Errorf("condition %q: want port = for port, path = for path, path = and regex = for regex, and nothing else", kind)
	}
	if port < 0 || port > 65535 {
		return c, fmt.Errorf("port %d out of range", port)
	}
	if regex != "" {
		var err error
		if c.Regex, err = regexp.Compile("(?m)" + regex); err != nil {
			return c, err
		}
	}
	return c, nil
}

// builtinWaitFor is wait_for(host, condition="ssh", timeout="5m", port=,
// path=, regex=): returns once the host accepts an SSH login, as a machine
// that was just made or that is rebooting, and once something listens on the
// port, the path exists or the file matches. It is not an operation: it
// takes no lease and changes nothing.
func builtinWaitFor(thr *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var (
		h         *Host
		kind      = "ssh"
		timeout   = "5m"
		port      int
		path, reg string
	)
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "host", &h, "condition?", &kind, "timeout?", &timeout, "port?", &port, "path?", &path, "regex?", &reg); err != nil {
		return nil, err
	}
	what, err := condition(kind, port, path, reg)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.Name(), err)
	}
	d, err := ParseDuration(timeout)
	if err != nil {
		return nil, fmt.Errorf("%s: timeout: %w", b.Name(), err)
	}
	tk, ctx, err := taskOf(thr)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.Name(), err)
	}
	r := runtimeOf(thr)
	if r.unknownHost(h.h) != "" {
		// a machine that does not exist yet: nothing to wait for
		return starlark.None, nil
	}
	if r.reach == nil {
		return nil, fmt.Errorf("%s: hosts cannot be reached here", b.Name())
	}
	// a step: when a run is resumed, the host may be gone again since
	if _, err := tk.Record(ctx, sched.Call{Host: h.h, Op: b.Name(), Site: callSite(thr)}, func(ctx context.Context) (any, error) {
		if ctx.Err() != nil {
			return nil, context.Cause(ctx)
		}
		wait, cancel := context.WithTimeout(ctx, d)
		defer cancel()
		start := time.Now()
		err := r.reach(wait, h.h, what)
		waited := map[string]any{"op": b.Name(), "host": h.h.Name, "wait": what.String(), "duration_ms": time.Since(start).Milliseconds()}
		if err != nil {
			waited["error"] = err.Error()
		}
		r.emit(tk.ID(), event.Exec, waited)
		if err == nil {
			return nil, nil
		}
		if ctx.Err() != nil {
			return nil, context.Cause(ctx)
		}
		kind := "unreachable"
		var oe *OpError
		if errors.As(err, &oe) {
			kind = oe.Kind
		}
		return nil, &OpError{Kind: kind, Host: h.h.Name, Op: b.Name(), Message: fmt.Sprintf("%s: %s: %v", b.Name(), h.h.Name, err)}
	}); err != nil {
		return nil, err
	}
	return starlark.None, nil
}

// threshold reads max_fail: a count or a percentage string ("10%").
func threshold(v starlark.Value) (sched.Threshold, error) {
	switch x := v.(type) {
	case nil, starlark.NoneType:
		return sched.Threshold{}, nil
	case starlark.Int:
		n, ok := x.Int64()
		if !ok || n < 0 || n > math.MaxInt32 {
			return sched.Threshold{}, fmt.Errorf("max_fail %s out of range", x)
		}
		return sched.Threshold{Count: int(n)}, nil
	case starlark.String:
		p, err := percent(string(x), 0)
		if err != nil {
			return sched.Threshold{}, fmt.Errorf("max_fail: %w", err)
		}
		return sched.Threshold{Percent: p}, nil
	}
	return sched.Threshold{}, fmt.Errorf("max_fail: want a number or a percentage, got %s", v.Type())
}

// percent reads a percentage such as 25%, from low to 100.
func percent(s string, low int) (int, error) {
	n, err := strconv.Atoi(strings.TrimSuffix(s, "%"))
	if !strings.HasSuffix(s, "%") || err != nil || n < low || n > 100 {
		return 0, fmt.Errorf("invalid percentage %q (%d%% to 100%%)", s, low)
	}
	return n, nil
}

// batches reads serial's batch: a count, a percentage or a list of them.
func batches(v starlark.Value) ([]fleet.Size, error) {
	one := func(v starlark.Value) (fleet.Size, error) {
		switch x := v.(type) {
		case starlark.Int:
			n, ok := x.Int64()
			if !ok || n < 1 || n > math.MaxInt32 {
				return fleet.Size{}, fmt.Errorf("batch %s out of range", x)
			}
			return fleet.Size{Count: int(n)}, nil
		case starlark.String:
			p, err := percent(string(x), 1)
			if err != nil {
				return fleet.Size{}, fmt.Errorf("batch: %w", err)
			}
			return fleet.Size{Percent: p}, nil
		}
		return fleet.Size{}, fmt.Errorf("batch: want a number or a percentage, got %s", v.Type())
	}
	switch x := v.(type) {
	case nil, starlark.NoneType:
		return nil, nil
	case *starlark.List:
		if x.Len() == 0 {
			return nil, errors.New("batch: empty list")
		}
		out := make([]fleet.Size, x.Len())
		for i := range out {
			z, err := one(x.Index(i))
			if err != nil {
				return nil, err
			}
			out[i] = z
		}
		return out, nil
	}
	z, err := one(v)
	return []fleet.Size{z}, err
}

// hostSetArg is the hosts that the function fname was given: a hostset, or a
// single host as a set of one. Hosts that a simulation cannot know are an
// error, since there is nothing to fan out to.
func hostSetArg(fname string, v starlark.Value) (*HostSet, error) {
	switch x := v.(type) {
	case *HostSet:
		return x, nil
	case *Host:
		return &HostSet{set: fleet.NewHostSet(x.h), hosts: []*Host{x}}, nil
	case *unknownVal:
		return nil, fmt.Errorf("%s: the hosts are %s, unknown until apply: a fan-out cannot be predicted", fname, x.origin)
	}
	return nil, fmt.Errorf("%s: want a hostset, got %s", fname, v.Type())
}

// body returns the sched.Body calling fn(host) in a new thread.
func (r *runtime) body(fn starlark.Callable, set *HostSet) sched.Body {
	byHost := map[*fleet.Host]*Host{}
	for _, h := range set.hosts {
		byHost[h.h] = h
	}
	return func(ctx context.Context, tk *sched.Task, h *fleet.Host) (any, error) {
		return r.call(ctx, tk, fn, starlark.Tuple{byHost[h]}, nil)
	}
}

// builtinParallel is parallel(hosts, body, limit=0, max_fail=0, fail_fast=False).
func builtinParallel(thr *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var (
		hosts    starlark.Value
		fn       starlark.Callable
		limit    int
		maxFail  starlark.Value
		failFast bool
	)
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "hosts", &hosts, "body", &fn, "limit?", &limit, "max_fail?", &maxFail, "fail_fast?", &failFast); err != nil {
		return nil, err
	}
	tk, ctx, err := taskOf(thr)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.Name(), err)
	}
	set, err := hostSetArg(b.Name(), hosts)
	if err != nil {
		return nil, err
	}
	mf, err := threshold(maxFail)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.Name(), err)
	}
	fn.Freeze()
	r := runtimeOf(thr)
	f, err := tk.Parallel(ctx, site(thr, 1), set.set, r.body(fn, set), sched.Policy{Limit: limit, MaxFail: mf, FailFast: failFast})
	if err != nil {
		return nil, err
	}
	return newPerHost(f, set), nil
}

// builtinSerial is serial(hosts, body, batch=None, max_fail=0, pause=None).
func builtinSerial(thr *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var (
		hosts   starlark.Value
		fn      starlark.Callable
		batch   starlark.Value
		maxFail starlark.Value
		pause   string
	)
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "hosts", &hosts, "body", &fn, "batch?", &batch, "max_fail?", &maxFail, "pause?", &pause); err != nil {
		return nil, err
	}
	tk, ctx, err := taskOf(thr)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.Name(), err)
	}
	set, err := hostSetArg(b.Name(), hosts)
	if err != nil {
		return nil, err
	}
	mf, err := threshold(maxFail)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.Name(), err)
	}
	sizes, err := batches(batch)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.Name(), err)
	}
	var p time.Duration
	if pause != "" {
		if p, err = ParseDuration(pause); err != nil {
			return nil, fmt.Errorf("%s: pause: %w", b.Name(), err)
		}
	}
	fn.Freeze()
	r := runtimeOf(thr)
	f, err := tk.Serial(ctx, site(thr, 1), set.set, r.body(fn, set), sched.SerialPolicy{Batch: sizes, MaxFail: mf, Pause: p})
	if err != nil {
		return nil, err
	}
	return newPerHost(f, set), nil
}

// builtinSpawn is spawn(fn, *args, **kwargs).
func builtinSpawn(thr *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if len(args) == 0 {
		return nil, fmt.Errorf("%s: missing function", b.Name())
	}
	fn, ok := args[0].(starlark.Callable)
	if !ok {
		return nil, fmt.Errorf("%s: want a function, got %s", b.Name(), args[0].Type())
	}
	tk, ctx, err := taskOf(thr)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.Name(), err)
	}
	rest := args[1:]
	fn.Freeze()
	rest.Freeze()
	for _, kv := range kwargs {
		kv.Freeze()
	}
	r := runtimeOf(thr)
	f, err := tk.Spawn(ctx, site(thr, 1), func(ctx context.Context, child *sched.Task) (any, error) {
		return r.call(ctx, child, fn, rest, kwargs)
	})
	if err != nil {
		return nil, err
	}
	return &Future{f: f}, nil
}

// builtinJoin is join(futures, max_fail=0): the values in the order given;
// a failure allowed by max_fail holds its Outcome.
func builtinJoin(thr *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var (
		list    *starlark.List
		maxFail starlark.Value
	)
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "futures", &list, "max_fail?", &maxFail); err != nil {
		return nil, err
	}
	tk, _, err := taskOf(thr)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.Name(), err)
	}
	mf, err := threshold(maxFail)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.Name(), err)
	}
	fs := make([]*sched.Future, list.Len())
	for i := range fs {
		f, ok := list.Index(i).(*Future)
		if !ok {
			return nil, fmt.Errorf("%s: [%d]: want a future, got %s", b.Name(), i, list.Index(i).Type())
		}
		fs[i] = f.f
	}
	outs, err := tk.Join(fs, mf)
	if err != nil {
		return nil, err
	}
	vs := make([]starlark.Value, len(outs))
	for i, o := range outs {
		if o.OK() {
			v, _ := o.Value.(starlark.Value)
			if v == nil {
				v = starlark.None
			}
			vs[i] = v
			continue
		}
		vs[i] = outcome(nil, o.Err)
	}
	return starlark.NewList(vs), nil
}

// builtinRuntimeHost is host(name, address=, port=, user=, become=,
// groups=, vars=): a host made by the program (spec §5). It is not added
// to ctx.fleet.
func builtinRuntimeHost(thr *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	// jump may be a Host value too, such as another host made at run time
	var through *fleet.Host
	rest := make([]starlark.Tuple, 0, len(kwargs))
	for _, kv := range kwargs {
		if h, ok := kv[1].(*Host); ok && kv[0] == starlark.String("jump") {
			through = h.h
			continue
		}
		rest = append(rest, kv)
	}
	if _, _, err := taskOf(thr); err != nil {
		return nil, fmt.Errorf("%s: %w", b.Name(), err)
	}
	r := runtimeOf(thr)
	var origins []string
	if r.checking() {
		args, rest, origins = r.knownHostArgs(args, rest)
	}
	spec, err := hostSpec(b.Name(), args, rest)
	if err != nil {
		return nil, err
	}
	spec.JumpHost = through
	h, err := r.inv.NewHost(spec)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.Name(), err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(origins) > 0 {
		r.unknownHosts[h] = strings.Join(origins, ", ")
	}
	return r.hosts.get(h)
}

// access is the arguments of host() and group() that say how to reach hosts.
type access struct {
	jump                  string
	password, become, key *Secret
}

func (a *access) args() []any {
	return []any{"jump?", &a.jump, "password?", &a.password, "become_password?", &a.become, "ssh_key?", &a.key}
}

// Access is what the arguments say about reaching a host: its jump host and
// the references of its passwords and of its key.
func (a *access) Access() (fleet.Access, error) {
	out := fleet.Access{Jump: a.jump}
	for _, f := range []struct {
		name string
		from *Secret
		to   *secret.Ref
	}{{"password", a.password, &out.Password}, {"become_password", a.become, &out.BecomePassword}, {"ssh_key", a.key, &out.SSHKey}} {
		if f.from == nil {
			continue
		}
		if f.from.value != nil || f.from.tmpl != nil {
			// shortcut: references only, until an operation that returns a login password needs more
			return out, fmt.Errorf("%s: want secret(...), not a secret that an operation returned", f.name)
		}
		*f.to = f.from.ref
	}
	return out, nil
}

// hostSpec reads the arguments of host() in programs and fleets.
func hostSpec(fname string, args starlark.Tuple, kwargs []starlark.Tuple) (fleet.Spec, error) {
	var (
		s      fleet.Spec
		groups *starlark.List
		vars   *starlark.Dict
		access access
		keys   starlark.Value = starlark.None
	)
	if err := starlark.UnpackArgs(fname, args, kwargs, append([]any{"name", &s.Name, "address?", &s.Address, "port?", &s.Port,
		"user?", &s.User, "become?", &s.Become, "groups?", &groups, "vars?", &vars, "host_key?", &keys}, access.args()...)...); err != nil {
		return s, err
	}
	var err error
	if keys != starlark.None {
		text, ok := keys.(starlark.String)
		if !ok {
			return s, fmt.Errorf("%s: host %s: host_key: want a string, got %s", fname, s.Name, keys.Type())
		}
		if s.HostKeys, err = fleet.ParseHostKeys(string(text)); err != nil {
			return s, fmt.Errorf("%s: host %s: %w", fname, s.Name, err)
		}
	}
	if s.Access, err = access.Access(); err != nil {
		return s, fmt.Errorf("%s: %w", fname, err)
	}
	if groups != nil {
		for i := range groups.Len() {
			g, ok := groups.Index(i).(starlark.String)
			if !ok {
				return s, fmt.Errorf("%s: groups[%d]: want a string, got %s", fname, i, groups.Index(i).Type())
			}
			s.Groups = append(s.Groups, string(g))
		}
	}
	if vars != nil {
		v, err := FromStarlark(vars, KeepSecrets)
		if err != nil {
			return s, fmt.Errorf("%s: vars%w", fname, prefixed(err))
		}
		s.Vars = v.(map[string]any)
	}
	return s, nil
}

// prefixed puts ": " before an error that does not start with a path.
func prefixed(err error) error {
	if m := err.Error(); strings.HasPrefix(m, "[") || strings.HasPrefix(m, ".") {
		return err
	}
	return fmt.Errorf(": %w", err)
}

// builtinHostSet is hostset([hosts...]).
func builtinHostSet(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var items starlark.Iterable = starlark.NewList(nil)
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 0, &items); err != nil {
		return nil, err
	}
	var hs []*fleet.Host
	byHost := map[*fleet.Host]*Host{}
	it := items.Iterate()
	defer it.Done()
	var v starlark.Value
	for i := 0; it.Next(&v); i++ {
		h, ok := v.(*Host)
		if !ok {
			return nil, fmt.Errorf("%s: [%d]: want a host, got %s", b.Name(), i, v.Type())
		}
		hs = append(hs, h.h)
		if byHost[h.h] == nil {
			byHost[h.h] = h
		}
	}
	set := fleet.NewHostSet(hs...)
	out := &HostSet{set: set}
	for _, h := range set.Hosts() {
		out.hosts = append(out.hosts, byHost[h])
	}
	return out, nil
}

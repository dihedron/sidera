package lang

import (
	"container/list"
	"fmt"
	"regexp"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
)

// Regular expressions in courses (.specs/sidera-course-text.md §2): RE2,
// whose time is linear in its input, so a pattern built from host output
// cannot make a course run forever.

const (
	maxPattern  = 4096
	maxReText   = 16 << 20
	maxPatterns = 1024 // compiled patterns cached in a run
	bytesAStep  = 64   // bytes of text a step of the budget pays for
)

// matchCtor names the records re gives back: type() is "match".
var matchCtor = starlark.String("match")

// reModule is the module re. The expressions are those of Go, whose time
// grows with the text only, so none can hang a run.
func reModule() *starlarkstruct.Module {
	return &starlarkstruct.Module{Name: "re", Members: starlark.StringDict{
		"match":    starlark.NewBuiltin("re.match", reFind),
		"search":   starlark.NewBuiltin("re.search", reFind),
		"find_all": starlark.NewBuiltin("re.find_all", reFindAll),
		"split":    starlark.NewBuiltin("re.split", reSplit),
		"sub":      starlark.NewBuiltin("re.sub", reSub),
		"escape":   starlark.NewBuiltin("re.escape", reEscape),
	}}
}

// patternCache is an LRU of compiled patterns, under the runtime's mu.
type patternCache struct {
	order *list.List // most recent first; values are *cachedPattern
	at    map[string]*list.Element
}

type cachedPattern struct {
	text string
	re   *regexp.Regexp
}

func (c *patternCache) Len() int { return c.order.Len() }

// pattern compiles p once per run.
func (r *runtime) pattern(p string) (*regexp.Regexp, error) {
	r.mu.Lock()
	if r.patterns == nil {
		r.patterns = &patternCache{order: list.New(), at: map[string]*list.Element{}}
	}
	if e, ok := r.patterns.at[p]; ok {
		r.patterns.order.MoveToFront(e)
		r.mu.Unlock()
		return e.Value.(*cachedPattern).re, nil
	}
	r.mu.Unlock()
	re, err := compilePattern(nil, p)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.patterns.at[p]; !ok {
		r.patterns.at[p] = r.patterns.order.PushFront(&cachedPattern{text: p, re: re})
		if r.patterns.order.Len() > maxPatterns {
			last := r.patterns.order.Back()
			r.patterns.order.Remove(last)
			delete(r.patterns.at, last.Value.(*cachedPattern).text)
		}
	}
	return re, nil
}

// compilePattern compiles p, through the run's cache when thr has a run.
func compilePattern(thr *starlark.Thread, p string) (*regexp.Regexp, error) {
	if len(p) > maxPattern {
		return nil, fmt.Errorf("pattern of %d bytes, more than %d", len(p), maxPattern)
	}
	if thr != nil {
		if r := runtimeOf(thr); r != nil {
			return r.pattern(p)
		}
	}
	re, err := regexp.Compile(p)
	if err != nil {
		return nil, fmt.Errorf("pattern does not compile: %w", err)
	}
	return re, nil
}

// chargeText counts a scan of text against thr's step budget.
func chargeText(thr *starlark.Thread, text string) error {
	thr.Steps += uint64(len(text)/bytesAStep + 1)
	if r := runtimeOf(thr); r != nil && thr.Steps >= r.maxSteps {
		if thr.OnMaxSteps != nil {
			thr.OnMaxSteps(thr)
		}
		return fmt.Errorf("%v (%d steps)", errBudget, r.maxSteps)
	}
	return nil
}

// textArgs refuses secrets among vals, and gives an Unknown when one of
// them is or carries an Unknown: the call is then not made.
func textArgs(thr *starlark.Thread, b *starlark.Builtin, vals ...starlark.Value) (starlark.Value, error) {
	for _, v := range vals {
		if _, ok := v.(*Secret); ok {
			return nil, fmt.Errorf("%s: a secret cannot be matched", b.Name())
		}
	}
	return unknownOf(thr, vals...), nil
}

// unknownOf is an Unknown with the origin of the first one in vals, or nil.
func unknownOf(thr *starlark.Thread, vals ...starlark.Value) starlark.Value {
	r := runtimeOf(thr)
	if r == nil {
		return nil
	}
	for _, v := range vals {
		if o := r.unknownsIn(v); len(o) > 0 {
			return r.unknown(o[0])
		}
	}
	return nil
}

// strArgs unpacks a call whose string parameters are names (one may end in
// ?, as for UnpackArgs) and an optional n, keeping the raw values so that a
// secret or an Unknown is seen before the type check.
func strArgs(thr *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple, names []string, n *int) ([]string, starlark.Value, error) {
	raw := make([]starlark.Value, len(names))
	pairs := make([]any, 0, 2*len(names)+2)
	for i, name := range names {
		pairs = append(pairs, name, &raw[i])
	}
	if n != nil {
		pairs = append(pairs, "n?", n)
	}
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, pairs...); err != nil {
		return nil, nil, err
	}
	if u, err := textArgs(thr, b, raw...); u != nil || err != nil {
		return nil, u, err
	}
	out := make([]string, len(raw))
	for i, v := range raw {
		s, ok := v.(starlark.String)
		if !ok {
			return nil, nil, fmt.Errorf("%s: for parameter %s: got %s, want string", b.Name(), names[i], v.Type())
		}
		out[i] = string(s)
	}
	if t := out[len(out)-1]; len(t) > maxReText {
		return nil, nil, fmt.Errorf("%s: text of %d bytes, more than %d", b.Name(), len(t), maxReText)
	}
	return out, nil, nil
}

// prepare compiles the pattern and charges the scan of text.
func prepare(thr *starlark.Thread, b *starlark.Builtin, pattern, text string) (*regexp.Regexp, error) {
	re, err := compilePattern(thr, pattern)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.Name(), err)
	}
	if err := chargeText(thr, text); err != nil {
		return nil, err
	}
	return re, nil
}

// match is the record of one match: loc as FindStringSubmatchIndex gives it.
func match(re *regexp.Regexp, text string, loc []int) starlark.Value {
	groups := make([]starlark.Value, 0, re.NumSubexp())
	named := starlark.NewDict(0)
	for i := 1; i <= re.NumSubexp(); i++ {
		if loc[2*i] < 0 {
			groups = append(groups, starlark.None)
			continue
		}
		g := starlark.String(text[loc[2*i]:loc[2*i+1]])
		groups = append(groups, g)
		if name := re.SubexpNames()[i]; name != "" {
			_ = named.SetKey(starlark.String(name), g)
		}
	}
	m := starlarkstruct.FromStringDict(matchCtor, starlark.StringDict{
		"text":   starlark.String(text[loc[0]:loc[1]]),
		"start":  starlark.MakeInt(loc[0]),
		"end":    starlark.MakeInt(loc[1]),
		"groups": starlark.NewList(groups),
		"named":  named,
	})
	m.Freeze()
	return m
}

// reFind is re.match and re.search.
func reFind(thr *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	s, u, err := strArgs(thr, b, args, kwargs, []string{"pattern", "text"}, nil)
	if u != nil || err != nil {
		return u, err
	}
	re, err := prepare(thr, b, s[0], s[1])
	if err != nil {
		return nil, err
	}
	// the leftmost match starts at 0 whenever one there exists
	loc := re.FindStringSubmatchIndex(s[1])
	if loc == nil || b.Name() == "re.match" && loc[0] != 0 {
		return starlark.None, nil
	}
	return match(re, s[1], loc), nil
}

// reFindAll is re.find_all(pattern, text, n): the first n matches, or all of
// them.
func reFindAll(thr *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	n := -1
	s, u, err := strArgs(thr, b, args, kwargs, []string{"pattern", "text"}, &n)
	if u != nil || err != nil {
		return u, err
	}
	re, err := prepare(thr, b, s[0], s[1])
	if err != nil {
		return nil, err
	}
	var out []starlark.Value
	for _, loc := range re.FindAllStringSubmatchIndex(s[1], n) {
		out = append(out, match(re, s[1], loc))
	}
	return starlark.NewList(out), nil
}

// reSplit is re.split(pattern, text, n): the parts of the text between the
// matches, at most n of them if n is given.
func reSplit(thr *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	n := -1
	s, u, err := strArgs(thr, b, args, kwargs, []string{"pattern", "text"}, &n)
	if u != nil || err != nil {
		return u, err
	}
	re, err := prepare(thr, b, s[0], s[1])
	if err != nil {
		return nil, err
	}
	parts := re.Split(s[1], n)
	out := make([]starlark.Value, len(parts))
	for i, p := range parts {
		out[i] = starlark.String(p)
	}
	return starlark.NewList(out), nil
}

// reSub is re.sub(pattern, repl, text, n): the text with the first n matches,
// or all, replaced by repl, where $1 or ${name} is a group. It stops when the
// result grows larger than maxReText.
func reSub(thr *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	n := -1
	s, u, err := strArgs(thr, b, args, kwargs, []string{"pattern", "repl", "text"}, &n)
	if u != nil || err != nil {
		return u, err
	}
	re, err := prepare(thr, b, s[0], s[2])
	if err != nil {
		return nil, err
	}
	text := s[2]
	var out []byte
	last := 0
	for _, loc := range re.FindAllStringSubmatchIndex(text, n) {
		out = append(out, text[last:loc[0]]...)
		out = re.ExpandString(out, s[1], text, loc)
		last = loc[1]
		if len(out) > maxReText {
			return nil, fmt.Errorf("%s: result larger than %d bytes", b.Name(), maxReText)
		}
	}
	return starlark.String(append(out, text[last:]...)), nil
}

// reEscape is re.escape(text): an expression that matches the text itself.
func reEscape(thr *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var v starlark.Value
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &v); err != nil {
		return nil, err
	}
	if u, err := textArgs(thr, b, v); u != nil || err != nil {
		return u, err
	}
	s, ok := v.(starlark.String)
	if !ok {
		return nil, fmt.Errorf("%s: got %s, want string", b.Name(), v.Type())
	}
	return starlark.String(regexp.QuoteMeta(string(s))), nil
}

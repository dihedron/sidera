package lang

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"text/template"
	"unicode"

	"go.starlark.net/starlark"

	"github.com/dihedron/sidera/internal/secret"
)

// template.render (.specs/sidera-conveniences.md §3): Go's text/template with
// the functions of templateFuncs, named and ordered as Sprig has them.

// templateRender is template.render(text, **data), or (src = file, **data):
// only the data given (no ambient variables), and missing keys are errors.
func templateRender(thr *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	name, text := "template", ""
	var values []starlark.Value
	if len(args) > 0 {
		// src is then a name like any other in the data
		if err := starlark.UnpackPositionalArgs(b.Name(), args, nil, 1, &text); err != nil {
			return nil, err
		}
	} else {
		i := slices.IndexFunc(kwargs, func(kv starlark.Tuple) bool { return kv[0] == starlark.String("src") })
		if i < 0 {
			return nil, fmt.Errorf("%s: want the text of the template, or src = the file it is in", b.Name())
		}
		src := kwargs[i][1]
		kwargs = slices.Delete(slices.Clone(kwargs), i, i+1)
		if u := unknownOf(thr, src); u != nil {
			return u, nil
		}
		s, ok := starlark.AsString(src)
		if !ok {
			return nil, fmt.Errorf("%s: src: want string, got %s", b.Name(), src.Type())
		}
		file, err := callerFile(thr, s)
		if err != nil {
			return nil, fmt.Errorf("%s: src %q: %w", b.Name(), s, err)
		}
		// git on Windows may check it out with CRLF; hosts want LF, as scripts have
		name, text = s, strings.ReplaceAll(string(file), "\r\n", "\n")
	}
	data := map[string]any{}
	for _, kv := range kwargs {
		k := string(kv[0].(starlark.String))
		v, err := FromStarlark(kv[1], HoldSecrets)
		if err != nil {
			return nil, fmt.Errorf("%s: %s: %w", b.Name(), k, err)
		}
		data[k] = v
		values = append(values, kv[1])
	}
	t, err := template.New(name).Option("missingkey=error").Funcs(templateFuncs).Parse(text)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.Name(), err)
	}
	// The place of an Unknown is marked in the text, which a function could
	// change or take for a value: with one, the whole text is unknown.
	if _, err := template.New(name).Parse(text); err != nil {
		if u := unknownOf(thr, values...); u != nil {
			return u, nil
		}
	}
	// with secrets, the result is a secret, rendered when it is used; this
	// rendering, with the secrets masked, reports a broken template here
	masked, held := withSecrets(data, func(*Secret) (any, error) { return "<secret>", nil })
	out, err := execute(t, masked.(map[string]any))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.Name(), err)
	}
	if held {
		return &Secret{ref: secret.Ref{Backend: "template", Location: "template.render"}, tmpl: &secretTemplate{t: t, data: data}}, nil
	}
	return starlark.String(out), nil
}

// execute renders the template, up to MaxTemplateSize.
func execute(t *template.Template, data map[string]any) (string, error) {
	out := &capped{max: MaxTemplateSize}
	if err := t.Execute(out, data); err != nil {
		return "", err
	}
	return out.String(), nil
}

// callerFile reads a file of the project, or of the module from Git that
// makes the call.
func callerFile(thr *starlark.Thread, rel string) ([]byte, error) {
	read, _ := thr.Local(localFiles).(func(from, rel string) ([]byte, error))
	pos, ok := callerPos(thr)
	if read == nil || !ok {
		return nil, errors.New("no project to read it from")
	}
	return read(pos.Filename(), rel)
}

// templateFuncs are pure: no clock, randomness or environment. Their errors
// name types and never values, which may be parts of a secret.
var templateFuncs = template.FuncMap{
	"lower":      strings.ToLower,
	"upper":      strings.ToUpper,
	"trim":       strings.TrimSpace,
	"trimPrefix": func(prefix, s string) string { return strings.TrimPrefix(s, prefix) },
	"trimSuffix": func(suffix, s string) string { return strings.TrimSuffix(s, suffix) },
	"contains":   func(sub, s string) bool { return strings.Contains(s, sub) },
	"hasPrefix":  func(prefix, s string) bool { return strings.HasPrefix(s, prefix) },
	"hasSuffix":  func(suffix, s string) bool { return strings.HasSuffix(s, suffix) },
	"splitList":  func(sep, s string) []any { return anys(strings.Split(s, sep)) },
	"replace":    replaceText,
	"join":       joinText,
	"indent":     indentText,
	"nindent":    func(n int, s string) (string, error) { t, err := indentText(n, s); return "\n" + t, err },
	"repeat":     repeatText,
	"quote":      quoteText,

	"default": func(def, v any) any {
		if isEmpty(v) {
			return def
		}
		return v
	},
	"ternary": func(yes, no any, cond bool) any {
		if cond {
			return yes
		}
		return no
	},
	"empty":  isEmpty,
	"hasKey": func(m map[string]any, k string) bool { _, ok := m[k]; return ok },
	"keys":   func(m map[string]any) []any { return anys(slices.Sorted(maps.Keys(m))) },
	"list":   func(v ...any) []any { return v },
	"add":    sum((*big.Int).Add, 0),
	"mul":    sum((*big.Int).Mul, 1),
	"sub":    arith((*big.Int).Sub),
	"div":    divide((*big.Int).Quo),
	"mod":    divide((*big.Int).Rem),

	"toJson":   toJSON,
	"toYaml":   toYAML,
	"shquote":  shQuote,
	"iniquote": iniQuote,
}

// anys is s as the list that templates work with.
func anys(s []string) []any {
	out := make([]any, len(s))
	for i, e := range s {
		out[i] = e
	}
	return out
}

// fits refuses a text of n bytes that no template may give: the functions
// that multiply their input ask before they build it.
func fits(n *big.Int) error {
	if n.Cmp(big.NewInt(MaxTemplateSize)) > 0 {
		return fmt.Errorf("a text larger than %d bytes", MaxTemplateSize)
	}
	return nil
}

func fitted(s string) (string, error) { return s, fits(big.NewInt(int64(len(s)))) }

// times is len(s) + n*per.
func times(s string, n, per int) *big.Int {
	x := new(big.Int).Mul(big.NewInt(int64(n)), big.NewInt(int64(per)))
	return x.Add(x, big.NewInt(int64(len(s))))
}

// replaceText is the function replace of templates. As with the other
// functions that can multiply their input, the size of the result is checked
// before it is built.
func replaceText(old, repl, s string) (string, error) {
	if err := fits(times(s, strings.Count(s, old), len(repl)-len(old))); err != nil {
		return "", err
	}
	return strings.ReplaceAll(s, old, repl), nil
}

// joinText is the function join of templates: the values as text, with sep
// between them.
func joinText(sep string, list []any) (string, error) {
	parts, size := make([]string, len(list)), 0
	for i, v := range list {
		s, err := scalarText(v)
		if err != nil {
			return "", err
		}
		parts[i] = s
		size += len(s)
	}
	n := times("", len(parts), len(sep))
	if err := fits(n.Add(n, big.NewInt(int64(size)))); err != nil {
		return "", err
	}
	return strings.Join(parts, sep), nil
}

// indentText is the function indent of templates: each line of s after n
// spaces, the first and the empty ones too.
func indentText(n int, s string) (string, error) {
	if n < 0 {
		return "", errors.New("a negative number of spaces")
	}
	if err := fits(times(s, strings.Count(s, "\n")+1, n)); err != nil {
		return "", err
	}
	pad := strings.Repeat(" ", n)
	return pad + strings.ReplaceAll(s, "\n", "\n"+pad), nil
}

// repeatText is the function repeat of templates: s, n times.
func repeatText(n int, s string) (string, error) {
	if n < 0 {
		return "", errors.New("a negative number of times")
	}
	if err := fits(times("", n, len(s))); err != nil {
		return "", err
	}
	return strings.Repeat(s, n), nil
}

// scalarText is a value as {{ }} writes it; None is empty.
func scalarText(v any) (string, error) {
	switch v := v.(type) {
	case nil:
		return "", nil
	case string:
		return v, nil
	case []any, map[string]any:
		return "", errors.New("want one value, not a list or a dict")
	}
	return fmt.Sprint(v), nil
}

// quoteText puts each value between double quotes, with Go's escapes.
func quoteText(vals ...any) (string, error) {
	var out []string
	for _, v := range vals {
		if v == nil {
			continue
		}
		s, err := scalarText(v)
		if err != nil {
			return "", err
		}
		out = append(out, strconv.Quote(s))
	}
	return fitted(strings.Join(out, " "))
}

// shQuote makes one word of sh, whatever the value holds.
func shQuote(v any) (string, error) {
	s, err := scalarText(v)
	if err != nil {
		return "", err
	}
	if strings.ContainsRune(s, 0) {
		return "", errors.New("a NUL cannot be in a word of sh")
	}
	return fitted("'" + strings.ReplaceAll(s, "'", `'\''`) + "'")
}

// iniQuote makes the value of an INI file: between double quotes, with a
// backslash before a quote and a backslash. A line cannot be escaped the same
// way for all readers of INI files, so that it is an error.
func iniQuote(v any) (string, error) {
	s, err := scalarText(v)
	if err != nil {
		return "", err
	}
	if strings.ContainsFunc(s, func(r rune) bool { return r != '\t' && unicode.IsControl(r) }) {
		return "", errors.New("a line break or a control character cannot be in a value of an INI file")
	}
	return fitted(`"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`)
}

// toJSON writes v on one line, with <, > and & as they are: the text goes to
// a configuration file, not to a web page.
func toJSON(v any) (string, error) {
	out := &capped{max: MaxTemplateSize}
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(out.String(), "\n"), nil
}

// toYAML writes v as YAML, without the newline at the end, so that a template
// can indent it.
func toYAML(v any) (string, error) {
	s, err := encodeYAML(normal(v), 2)
	if err != nil {
		return "", err
	}
	return fitted(strings.TrimSuffix(s, "\n"))
}

// normal is v with the int that templates make (len, a literal) as int64.
func normal(v any) any {
	switch v := v.(type) {
	case int:
		return int64(v)
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = normal(e)
		}
		return out
	}
	return v
}

// isEmpty says whether v is none, zero, false, "" or a list or map without
// members.
func isEmpty(v any) bool {
	if v == nil {
		return true
	}
	switch r := reflect.ValueOf(v); r.Kind() {
	case reflect.Slice, reflect.Map:
		return r.Len() == 0
	default:
		return r.IsZero()
	}
}

type operator = func(z, x, y *big.Int) *big.Int

// arith is an operation on whole numbers of 64 bits, checked for overflow.
func arith(op operator) func(a, b any) (int64, error) {
	return func(a, b any) (int64, error) {
		x, err := whole(a)
		if err != nil {
			return 0, err
		}
		y, err := whole(b)
		if err != nil {
			return 0, err
		}
		z := op(new(big.Int), x, y)
		if !z.IsInt64() {
			return 0, errors.New("the result is out of the range of 64 bits")
		}
		return z.Int64(), nil
	}
}

// divide is an operation that needs a second number other than zero.
func divide(op operator) func(a, b any) (int64, error) {
	return func(a, b any) (int64, error) {
		if y, err := whole(b); err == nil && y.Sign() == 0 {
			return 0, errors.New("division by zero")
		}
		return arith(op)(a, b)
	}
}

// sum applies op to any count of numbers, beginning with start.
func sum(op operator, start int64) func(vals ...any) (int64, error) {
	return func(vals ...any) (int64, error) {
		out := start
		for _, v := range vals {
			var err error
			if out, err = arith(op)(out, v); err != nil {
				return 0, err
			}
		}
		return out, nil
	}
}

// whole is v as a whole number; a float is refused, not rounded.
func whole(v any) (*big.Int, error) {
	switch v := v.(type) {
	case int:
		return big.NewInt(int64(v)), nil
	case int64:
		return big.NewInt(v), nil
	}
	return nil, fmt.Errorf("want a whole number, got %T", v)
}

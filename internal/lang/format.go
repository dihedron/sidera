package lang

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
	"go.yaml.in/yaml/v3"
	"golang.org/x/text/width"

	"github.com/dihedron/sidera/internal/secret"
)

// Text that courses write (.specs/sidera-course-text.md §3, §4): YAML out,
// and tables.

const (
	maxTableRows    = 10_000
	maxTableColumns = 64
	maxTable        = 4 << 20
)

// formatModule is the module format, for text that people read.
func formatModule() *starlarkstruct.Module {
	return &starlarkstruct.Module{Name: "format", Members: starlark.StringDict{
		"table": starlark.NewBuiltin("format.table", formatTable),
	}}
}

// --- yaml.encode -------------------------------------------------------------

// yamlEncode is yaml.encode(value, indent = 2).
func yamlEncode(thr *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var (
		v      starlark.Value
		indent = 2
	)
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "value", &v, "indent?", &indent); err != nil {
		return nil, err
	}
	if indent != 2 && indent != 4 {
		return nil, fmt.Errorf("%s: indent is 2 or 4, not %d", b.Name(), indent)
	}
	if u := unknownOf(thr, v); u != nil {
		return u, nil
	}
	data, err := FromStarlark(v, HoldSecrets)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.Name(), err)
	}
	// with secrets, the result is a secret, encoded when it is used; this
	// encoding, with the secrets masked, reports what cannot be encoded here
	masked, held := withSecrets(data, func(*Secret) (any, error) { return "<secret>", nil })
	out, err := encodeYAML(masked, indent)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.Name(), err)
	}
	if held {
		return &Secret{ref: secret.Ref{Backend: "template", Location: "yaml.encode"}, tmpl: &secretTemplate{data: map[string]any{"v": data}, yamlIndent: indent}}, nil
	}
	return starlark.String(out), nil
}

// encodeYAMLValue is yaml.encode of a value that holds no secret.
func encodeYAMLValue(v starlark.Value, indent int) (string, error) {
	data, err := FromStarlark(v, RefuseSecrets)
	if err != nil {
		return "", err
	}
	return encodeYAML(data, indent)
}

// encodeYAML writes plain data as YAML: keys sorted, no anchors or tags, and
// strings quoted whenever a YAML 1.1 or 1.2 reader would take them for
// something else, so that they decode as strings.
func encodeYAML(data any, indent int) (string, error) {
	n, err := yamlNode(data, 0)
	if err != nil {
		return "", err
	}
	out := &capped{max: MaxYAMLSize}
	enc := yaml.NewEncoder(out)
	enc.SetIndent(indent)
	if err := enc.Encode(n); err != nil {
		return "", err
	}
	if err := enc.Close(); err != nil {
		return "", err
	}
	return out.String(), nil
}

// yaml11 matches the plain scalars that a YAML 1.1 reader (PyYAML, for one)
// takes for a boolean, a sexagesimal number or an octal one, and YAML 1.2
// does not.
var yaml11 = regexp.MustCompile(`^(?:[yY]|[yY]es|YES|[nN]|[nN]o|NO|[oO]n|ON|[oO]ff|OFF|[-+]?[0-9][0-9_]*(?::[0-5]?[0-9])+(?:\.[0-9_]*)?|[-+]?0[0-7_]+|[-+]?0b[01_]+)$`)

// yamlNode turns a plain value into a node of YAML that every reader takes
// for the same value: keys are sorted, floats always look like floats, and a
// string that YAML 1.1 would read as something else is quoted. A text of
// several lines is written as a block when a block can hold it exactly.
func yamlNode(v any, depth int) (*yaml.Node, error) {
	if depth > maxDepth {
		return nil, fmt.Errorf("value nested deeper than %d", maxDepth)
	}
	scalar := func(tag, value string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: value} }
	switch x := v.(type) {
	case nil:
		return scalar("!!null", "null"), nil
	case bool:
		return scalar("!!bool", strconv.FormatBool(x)), nil
	case int64:
		return scalar("!!int", strconv.FormatInt(x, 10)), nil
	case float64:
		s := strconv.FormatFloat(x, 'g', -1, 64)
		if !strings.ContainsAny(s, ".e") {
			s += ".0"
		}
		return scalar("!!float", s), nil
	case string:
		n := scalar("!!str", x)
		switch {
		case yaml11.MatchString(x):
			n.Style = yaml.DoubleQuotedStyle
		case strings.Contains(x, "\n") && literalSafe(x):
			n.Style = yaml.LiteralStyle
		case strings.Contains(x, "\n"):
			// the encoder would write a block anyway, which would not keep it
			n.Style = yaml.DoubleQuotedStyle
		}
		return n, nil
	case []any:
		n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		if len(x) == 0 {
			n.Style = yaml.FlowStyle
		}
		for _, e := range x {
			c, err := yamlNode(e, depth+1)
			if err != nil {
				return nil, err
			}
			n.Content = append(n.Content, c)
		}
		return n, nil
	case map[string]any:
		n := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		if len(x) == 0 {
			n.Style = yaml.FlowStyle
		}
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			kn, err := yamlNode(k, depth+1)
			if err != nil {
				return nil, err
			}
			c, err := yamlNode(x[k], depth+1)
			if err != nil {
				return nil, err
			}
			n.Content = append(n.Content, kn, c)
		}
		return n, nil
	}
	return nil, fmt.Errorf("cannot encode a value of type %T", v)
}

// literalSafe tells whether a block scalar (|) keeps s as it is: printable
// text, no carriage returns or line separators, which a block would turn
// into line breaks, no space or tab around a line, and no blank first line.
func literalSafe(s string) bool {
	for _, line := range strings.Split(s, "\n") {
		if strings.TrimSpace(line) != line {
			return false
		}
	}
	if s[0] == '\n' {
		return false
	}
	for _, r := range s {
		if r != '\n' && (!unicode.IsPrint(r) || r == '\u0085' || r == '\u2028' || r == '\u2029' || r == '\ufeff') {
			return false
		}
	}
	return true
}

// --- format.table ------------------------------------------------------------

// formatTable is format.table(rows, header, align): the rows as columns of
// text. When a row or the header is not known yet, neither is the table.
func formatTable(thr *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var rows, header, align starlark.Value = nil, starlark.None, starlark.None
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "rows", &rows, "header?", &header, "align?", &align); err != nil {
		return nil, err
	}
	if u := unknownOf(thr, rows, header); u != nil {
		return u, nil
	}
	out, err := table(rows, header, align)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.Name(), err)
	}
	return starlark.String(out), nil
}

// sequence is the elements of a list or a tuple.
func sequence(v starlark.Value) ([]starlark.Value, bool) {
	switch x := v.(type) {
	case *starlark.List:
		out := make([]starlark.Value, x.Len())
		for i := range out {
			out[i] = x.Index(i)
		}
		return out, true
	case starlark.Tuple:
		return x, true
	}
	return nil, false
}

// cells are the texts of a row's values: str(), and "" for None.
func cells(i int, row []starlark.Value) ([]string, error) {
	out := make([]string, len(row))
	for j, v := range row {
		switch x := v.(type) {
		case *Secret:
			return nil, fmt.Errorf("a secret cannot be shown")
		case starlark.NoneType:
		case starlark.String:
			out[j] = string(x)
		default:
			out[j] = v.String()
		}
		if strings.ContainsAny(out[j], "\n\t\r") {
			return nil, fmt.Errorf("row %d, column %d: a newline or a tab breaks the table", i, j)
		}
	}
	return out, nil
}

// table lays rows out in columns. header and align are None or sequences.
func table(rows, header, align starlark.Value) (string, error) {
	list, ok := sequence(rows)
	if !ok {
		return "", fmt.Errorf("rows: got %s, want list or tuple", rows.Type())
	}
	if len(list) > maxTableRows {
		return "", fmt.Errorf("%d rows, more than %d", len(list), maxTableRows)
	}
	var text [][]string
	if header != nil && header != starlark.None {
		h, ok := sequence(header)
		if !ok {
			return "", fmt.Errorf("header: got %s, want list or tuple", header.Type())
		}
		c, err := cells(0, h)
		if err != nil {
			return "", fmt.Errorf("header: %w", err)
		}
		text = append(text, c)
	}
	headed := len(text)
	for i, r := range list {
		row, ok := sequence(r)
		if !ok {
			return "", fmt.Errorf("row %d: got %s, want list or tuple", i, r.Type())
		}
		c, err := cells(i, row)
		if err != nil {
			return "", err
		}
		text = append(text, c)
	}
	if len(text) == 0 {
		return "", nil
	}
	cols := len(text[0])
	if cols > maxTableColumns {
		return "", fmt.Errorf("%d columns, more than %d", cols, maxTableColumns)
	}
	for i, c := range text[headed:] {
		if len(c) != cols {
			return "", fmt.Errorf("row %d has %d cells, want %d", i, len(c), cols)
		}
	}
	right := make([]bool, cols)
	if align != nil && align != starlark.None {
		a, ok := sequence(align)
		if !ok {
			return "", fmt.Errorf("align: got %s, want list or tuple", align.Type())
		}
		if len(a) != cols {
			return "", fmt.Errorf("align has %d columns, want %d", len(a), cols)
		}
		for j, v := range a {
			switch v {
			case starlark.String("left"):
			case starlark.String("right"):
				right[j] = true
			default:
				return "", fmt.Errorf("align: %s is not \"left\" or \"right\"", v)
			}
		}
	}
	widths := make([]int, cols)
	for _, row := range text {
		for j, c := range row {
			widths[j] = max(widths[j], displayWidth(c))
		}
	}
	if headed > 0 {
		rule := make([]string, cols)
		for j, w := range widths {
			rule[j] = strings.Repeat("-", w)
		}
		text = slices.Insert(text, 1, rule)
	}
	var out strings.Builder
	for _, row := range text {
		last := len(row) - 1
		for last >= 0 && row[last] == "" {
			last--
		}
		for j := 0; j <= last; j++ {
			pad := strings.Repeat(" ", widths[j]-displayWidth(row[j]))
			switch {
			case right[j]:
				out.WriteString(pad + row[j])
			case j < last:
				out.WriteString(row[j] + pad)
			default:
				out.WriteString(row[j])
			}
			if j < last {
				out.WriteString("  ")
			}
		}
		out.WriteByte('\n')
		if out.Len() > maxTable {
			return "", fmt.Errorf("table larger than %d bytes", maxTable)
		}
	}
	return out.String(), nil
}

// displayWidth is the number of terminal columns s takes: two for a wide
// East Asian character, none for a combining mark, one otherwise.
func displayWidth(s string) int {
	n := 0
	for _, r := range s {
		switch {
		case unicode.In(r, unicode.Mn, unicode.Me):
		case width.LookupRune(r).Kind() == width.EastAsianWide || width.LookupRune(r).Kind() == width.EastAsianFullwidth:
			n += 2
		default:
			n++
		}
	}
	return n
}

package lsp

import (
	"cmp"
	"strings"

	"github.com/dihedron/sidera/internal/lang"
)

// The texts come from modules and plugins of others: they are shown as they
// are written, and nothing in them is a link, a picture or HTML.
var escaper = strings.NewReplacer(
	`\`, `\\`, "`", "\\`", "*", `\*`, "_", `\_`, "[", `\[`, "]", `\]`, "<", `\<`, ">", `\>`, "#", `\#`, "|", `\|`, "~", `\~`, "!", `\!`, "&", "&amp;",
	// a bare address would become a link
	"://", ":&#47;/",
)

// prose is a text as Markdown that shows it as it is, without control
// characters.
func prose(s string) string { return escaper.Replace(clean(s)) }

// clean takes the control characters out of a text, but for the line ends.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r < ' ' && r != '\n' || r >= 0x7f && r < 0xa0 || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069 {
			return ' ' // the last two ranges turn the direction of the text
		}
		return r
	}, s)
}

// code is a block of Starlark. Its fence is longer than any in the text.
func code(s string) string {
	fence := "```"
	for strings.Contains(s, fence) {
		fence += "`"
	}
	return fence + "python\n" + clean(s) + "\n" + fence
}

// describe tells in Markdown what a symbol is. runs is what a function may
// run, and source the line that makes a constant; both may be empty.
func describe(s *lang.Symbol, runs, source string) string {
	var parts []string
	add := func(text string) {
		if text != "" {
			parts = append(parts, text)
		}
	}
	switch {
	case s.Op != nil:
		d, _ := lang.ReadOperationDoc(s.Op.Name(), s.Op.Desc.GetDoc())
		add(code(s.Op.Name()))
		add(prose(lang.Summary([]lang.Use{s.Op.Use()}, false)))
		add(prose(d.Summary))
		add(prose(d.Text))
		add(fields("Arguments", s.Op.Inputs()))
		add(fields("Output", s.Op.Outputs()))
		add(titled("Fails", d.Fails))
		if d.Example != "" {
			add("**Example**\n\n" + code(d.Example))
		}
	case s.Ops != nil: // a namespace has no text of its own: its operations tell what it is for
		add(code(s.Name))
		var ops []lang.Field
		for _, o := range s.Ops {
			d, _ := lang.ReadOperationDoc(o.Name(), o.Desc.GetDoc())
			ops = append(ops, lang.Field{Name: o.Desc.GetName(), Type: lang.Summary([]lang.Use{o.Use()}, false), Doc: d.Summary})
		}
		add(fields("Operations", ops))
	case s.Func != nil:
		f := s.Func
		add(code("def " + f.Signature))
		text, _, _ := strings.Cut(f.Text, "\nArgs:")
		for _, section := range []string{"Returns", "Fails", "Example"} {
			text, _, _ = strings.Cut(text, "\n"+section+":")
		}
		add(prose(strings.TrimSpace(text)))
		var args []lang.Field
		for _, a := range f.Args {
			if a.Doc != "" {
				args = append(args, lang.Field{Name: a.Name, Type: a.Type, Default: a.Default, Doc: a.Doc})
			}
		}
		add(fields("Arguments", args))
		if f.Returns != nil {
			add("**Returns** " + prose(strings.TrimPrefix(f.Returns.Type+": "+f.Returns.Doc, ": ")))
		}
		add(titled("Fails", f.Fails))
		if f.Example != "" {
			add("**Example**\n\n" + code(f.Example))
		}
		add(titled("Operations", runs))
	case s.Module != nil:
		add(code(s.Name))
		add(prose(s.Module.Text))
	default:
		text := s.Name
		if t := s.Type(); t != "" {
			text += ": " + t
		}
		if s.Value != nil && s.Value.Default != "" {
			text += " = " + s.Value.Default
		}
		add(code(cmp.Or(source, text)))
		if s.Value != nil {
			add(prose(s.Value.Doc))
		}
	}
	return strings.Join(parts, "\n\n")
}

// signature writes a call with all that it takes, and tells where each argument
// is in it, in UTF-16 units.
func signature(name string, args []*lang.Symbol) (label string, at [][2]int) {
	var b strings.Builder
	n := 0
	put := func(s string) {
		s = strings.ReplaceAll(clean(s), "\n", " ")
		b.WriteString(s)
		n += units(s)
	}
	put(name + "(")
	for i, a := range args {
		if i > 0 {
			put(", ")
		}
		from := n
		put(a.Name)
		if t := a.Type(); t != "" {
			put(": " + t)
		}
		if a.Value != nil && a.Value.Default != "" {
			put(" = " + a.Value.Default)
		}
		at = append(at, [2]int{from, n})
	}
	put(")")
	return b.String(), at
}

// titled is a paragraph with a title, or "" without a text.
func titled(title, text string) string {
	if text == "" {
		return ""
	}
	return "**" + title + "** " + prose(text)
}

// fields is a list of the arguments or of the outputs of an operation, or ""
// without any.
func fields(title string, fs []lang.Field) string {
	if len(fs) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("**" + title + "**\n")
	for _, f := range fs {
		b.WriteString("\n- **" + prose(f.Name) + "**")
		if f.Type != "" {
			b.WriteString(" (" + prose(f.Type) + ")")
		}
		if f.Doc != "" {
			b.WriteString(": " + prose(strings.ReplaceAll(f.Doc, "\n", " ")))
		}
		if f.Default != "" {
			b.WriteString(" Default: " + prose(f.Default) + ".")
		}
	}
	return b.String()
}

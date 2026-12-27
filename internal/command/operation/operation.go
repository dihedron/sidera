// Package operation is the operation object of the command line (spec §9,
// §13): sidera operation list | show, the reference that plugin
// manifests carry.
package operation

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/dihedron/sidera/internal/exitcode"
	"github.com/dihedron/sidera/internal/lang"
	"github.com/dihedron/sidera/internal/plugin"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

// Stdout is where the commands print; tests replace it.
var Stdout io.Writer = os.Stdout

// Operation groups the verbs on operations.
type Operation struct {
	List List `command:"list" description:"List the operations of the project's plugins"`
	Show Show `command:"show" description:"Print the arguments and the output of an operation"`
}

// open starts the plugins of the current directory's project.
func open() (*plugin.Set, error) {
	root, err := plugin.Root(".")
	if err != nil {
		return nil, err
	}
	s, err := plugin.Open(context.Background(), plugin.Options{Root: root, Manifests: true})
	if err != nil {
		return nil, exitcode.With(exitcode.Usage, err)
	}
	return s, nil
}

// List lists the operations.
type List struct{}

// Execute prints one operation per line.
func (c *List) Execute([]string) error {
	s, err := open()
	if err != nil {
		return err
	}
	defer s.Close()
	w := tabwriter.NewWriter(Stdout, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "OPERATION\tKIND\tEFFECT\tPLUGIN\tDESCRIPTION") // Flush reports errors
	for _, o := range s.Operations() {
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", o.Name(), kind(o), effect(o), o.Plugin, line(summary(o)))
	}
	return w.Flush()
}

// Show describes one operation.
type Show struct {
	Args struct {
		Name string `positional-arg-name:"NAMESPACE.NAME" description:"The operation" required:"yes"`
	} `positional-args:"yes" required:"yes"`
}

// Execute prints the operation.
func (c *Show) Execute([]string) error {
	s, err := open()
	if err != nil {
		return err
	}
	defer s.Close()
	o := s.Operation(c.Args.Name)
	if o == nil {
		return exitcode.With(exitcode.Failed, fmt.Errorf("no operation %q: see \"sidera operation list\"", c.Args.Name))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s (%s, plugin %s)\n", o.Name(), kind(o), o.Plugin)
	// what is wrong with the format is for the author of the plugin
	d, _ := lang.ReadOperationDoc(o.Name(), o.Desc.GetDoc())
	if d.Summary != "" {
		fmt.Fprintf(&b, "%s\n", line(d.Summary))
	}
	b.WriteString(traits(o))
	paragraphs(&b, "\n", d.Text)
	fields(&b, "Arguments", o.Inputs())
	fields(&b, "Output", o.Outputs())
	paragraphs(&b, "\nFails:\n", d.Fails)
	if d.Example != "" {
		b.WriteString("\nExample:\n")
		for l := range strings.SplitSeq(d.Example, "\n") {
			b.WriteString("  " + line(l) + "\n")
		}
	}
	_, err = io.WriteString(Stdout, b.String())
	return err
}

// summary is the first line of the documentation of an operation.
func summary(o *lang.Operation) string {
	first, _, _ := strings.Cut(strings.TrimSpace(o.Desc.GetDoc()), "\n")
	return first
}

// width is where a paragraph is wrapped.
const width = 80

// paragraphs writes a text after a title, wrapped, with an empty line between
// two paragraphs. Nothing when there is no text.
func paragraphs(b *strings.Builder, title, text string) {
	if text == "" {
		return
	}
	b.WriteString(title)
	for i, p := range strings.Split(text, "\n\n") {
		if i > 0 {
			b.WriteString("\n")
		}
		n := 0
		for _, w := range strings.Fields(line(p)) {
			switch {
			case n == 0:
			case n+1+len(w) > width:
				b.WriteString("\n")
				n = 0
			default:
				b.WriteString(" ")
				n++
			}
			b.WriteString(w)
			n += len(w)
		}
		b.WriteString("\n")
	}
}

func kind(o *lang.Operation) string {
	return strings.ToLower(strings.TrimPrefix(o.Desc.GetKind().String(), "OPERATION_KIND_"))
}

// effect is the mark of an operation; connect, which makes an endpoint, has none.
func effect(o *lang.Operation) string {
	if o.Desc.GetKind() == pluginv1.OperationKind_OPERATION_KIND_CONNECT {
		return "-"
	}
	return o.Effect()
}

// traits says what the flags of the manifest mean for a caller.
func traits(o *lang.Operation) string {
	d := o.Desc
	if d.GetKind() == pluginv1.OperationKind_OPERATION_KIND_CONNECT {
		return ""
	}
	ts := []string{o.Effect()}
	if d.GetClaimed() {
		ts = append(ts, "as the author of its script says")
	}
	if d.GetChangesController() {
		ts = append(ts, "changes the controller")
	}
	if d.GetRequiresBecome() {
		ts = append(ts, "needs _become")
	}
	if d.GetHostConcurrent() {
		ts = append(ts, "may run next to other operations on a host")
	}
	if t := d.GetDefaultTimeout(); t != "" {
		ts = append(ts, "timeout "+t)
	}
	return strings.Join(ts, ", ") + "\n"
}

// fields writes the table of the arguments or of the outputs of an operation,
// with the default at the end of the description. Nothing when there are
// none.
func fields(b *strings.Builder, title string, fs []lang.Field) {
	if len(fs) == 0 {
		return
	}
	fmt.Fprintf(b, "\n%s:\n", title)
	w := tabwriter.NewWriter(b, 0, 4, 2, ' ', 0)
	for _, f := range fs {
		doc := line(f.Doc)
		if f.Default != "" {
			doc = strings.TrimSpace(doc + " (default " + f.Default + ")")
		}
		_, _ = fmt.Fprintf(w, "  %s\t%s\t%s\n", f.Name, f.Type, doc) // into memory
	}
	_ = w.Flush()
}

// line keeps a plugin's text to one line, without control characters.
func line(s string) string {
	return strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return ' '
		}
		return r
	}, s)
}

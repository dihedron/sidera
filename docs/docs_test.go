// Package docs holds the tests that keep the sidera Manual complete
// (.specs/sidera-docs.md §4): the manual is AsciiDoc in this directory, set
// as a PDF by aldvs through build.sh.
package docs

import (
	"context"
	"flag"
	"fmt"
	"go.starlark.net/syntax"
	"go/ast"
	"go/doc"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/dihedron/sidera/internal/command"
	"github.com/dihedron/sidera/internal/config"
	"github.com/dihedron/sidera/internal/lang"
	"github.com/dihedron/sidera/internal/plugin"
	"github.com/dihedron/sidera/internal/std"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
	"github.com/dihedron/sidera/pkg/sdk"
	"github.com/jessevdk/go-flags"
	"go.starlark.net/starlarkstruct"
	"go.yaml.in/yaml/v3"
)

var update = flag.Bool("update", false, "rewrite the generated parts of the manual")

// read is the text of a file of the manual, with LF line ends.
func read(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.FromSlash(name))
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n")
}

// manual is the text of the master and of every chapter it includes.
func manual(t *testing.T) string {
	t.Helper()
	master, err := os.ReadFile("manual.adoc")
	if err != nil {
		t.Fatal(err)
	}
	text := string(master)
	for _, m := range regexp.MustCompile(`(?m)^include::([^\[]+)\[`).FindAllStringSubmatch(text, -1) {
		b, err := os.ReadFile(filepath.FromSlash(m[1]))
		if err != nil {
			t.Fatalf("manual.adoc includes %s: %v", m[1], err)
		}
		text += "\n" + string(b)
	}
	// a Windows checkout may turn the line ends into CRLF
	return strings.ReplaceAll(text, "\r\n", "\n")
}

// Part I names every platform a release is built for, every package format
// and the checksum files, as .goreleaser.yaml makes them.
func TestSetupNamesTheRelease(t *testing.T) {
	b, err := os.ReadFile("../.goreleaser.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var release struct {
		Builds []struct {
			Goos   []string `yaml:"goos"`
			Goarch []string `yaml:"goarch"`
		} `yaml:"builds"`
		Nfpms []struct {
			Formats []string `yaml:"formats"`
		} `yaml:"nfpms"`
		Checksum struct {
			Name string `yaml:"name_template"`
		} `yaml:"checksum"`
	}
	if err := yaml.Unmarshal(b, &release); err != nil {
		t.Fatal(err)
	}
	text := manual(t)
	want := []string{release.Checksum.Name, release.Checksum.Name + ".asc"}
	for _, b := range release.Builds {
		want = append(want, b.Goos...)
		want = append(want, b.Goarch...)
	}
	for _, n := range release.Nfpms {
		for _, f := range n.Formats {
			want = append(want, "."+f)
		}
	}
	if len(want) < 8 {
		t.Fatalf("too little read from .goreleaser.yaml: %v", want)
	}
	for _, w := range want {
		if !strings.Contains(text, w) {
			t.Errorf("the manual does not name %q, which a release has", w)
		}
	}
}

// code is what the manual shows as code: its listings and its `spans`.
func code(text string) string {
	var b strings.Builder
	in := false
	for _, line := range strings.Split(text, "\n") {
		if line == "----" {
			in = !in
			continue
		}
		if in {
			b.WriteString(line + "\n")
		}
	}
	for _, m := range regexp.MustCompile("`([^`]+)`").FindAllStringSubmatch(text, -1) {
		b.WriteString(m[1] + "\n")
	}
	return b.String()
}

// Every "sidera OBJECT [VERB]" the manual shows as code is a command sidera
// has, so that a command renamed or removed breaks this test until the
// manual follows.
func TestCommandsExist(t *testing.T) {
	p := flags.NewParser(&command.Commands{}, flags.Default)
	seen := 0
	for _, m := range regexp.MustCompile(`(?m)\bsidera ([a-z]+)(?: ([a-z]+))?`).FindAllStringSubmatch(code(manual(t)), -1) {
		c := p.Find(m[1])
		if c == nil {
			t.Errorf("the manual shows %q: sidera has no command %s", m[0], m[1])
			continue
		}
		seen++
		if m[2] != "" && len(c.Commands()) > 0 && c.Find(m[2]) == nil {
			t.Errorf("the manual shows %q: %s has no verb %s", m[0], m[1], m[2])
		}
	}
	if seen < 10 {
		t.Errorf("only %d commands found in the manual", seen)
	}
}

// commandsFile is the reference of the commands, generated from the parser.
const commandsFile = "manual/generated/commands.adoc"

// cell escapes the table separator in text.
func cell(s string) string { return strings.ReplaceAll(s, "|", "\\|") }

// flagName is an option named in a description.
var flagName = regexp.MustCompile(`(^|[\s(])(--[a-z][a-z-]*)`)

// prose is a description for a cell: options named in it become code,
// which AsciiDoc does not set as a dash.
func prose(s string) string { return flagName.ReplaceAllString(cell(s), "$1`$2`") }

// options are the visible options of a group and of the groups within it.
func options(g *flags.Group) []*flags.Option {
	var all []*flags.Option
	for _, o := range g.Options() {
		if !o.Hidden {
			all = append(all, o)
		}
	}
	for _, sub := range g.Groups() {
		all = append(all, options(sub)...)
	}
	return all
}

// reference renders every command that does something: its description,
// its arguments and its options.
func reference(b *strings.Builder, c *flags.Command, path string) {
	if len(c.Commands()) > 0 {
		for _, sub := range c.Commands() {
			reference(b, sub, path+" "+sub.Name)
		}
		return
	}
	usage := path
	opts := options(c.Group)
	if len(opts) > 0 {
		usage += " [OPTIONS]"
	}
	for _, a := range c.Args() {
		if a.Required <= 0 { // -1 when not required
			usage += " [" + a.Name + "]"
		} else {
			usage += " " + a.Name
		}
	}
	fmt.Fprintf(b, "==== %s\n\n%s.\n\n`%s`\n", path, strings.TrimSuffix(c.ShortDescription, "."), usage)
	if len(c.Args()) > 0 || len(opts) > 0 {
		b.WriteString("\n[cols=\"3,5\"]\n|===\n| Argument or option | Meaning\n")
		for _, a := range c.Args() {
			fmt.Fprintf(b, "\n| `%s`\n| %s\n", a.Name, prose(a.Description))
		}
		for _, o := range opts {
			var names []string
			if o.ShortName != 0 {
				names = append(names, "`-"+string(o.ShortName)+"`")
			}
			long := "--" + o.LongName
			if o.Field().Type.Kind() != reflect.Bool {
				v := o.ValueName
				if len(o.Choices) > 0 {
					v = strings.Join(o.Choices, "|")
				}
				long += "=" + v
			}
			names = append(names, "`"+cell(long)+"`")
			meaning := o.Description
			if len(o.Default) > 0 && o.DefaultMask != "-" {
				meaning += " (default: " + strings.Join(o.Default, ", ") + ")"
			}
			fmt.Fprintf(b, "\n| %s\n| %s\n", strings.Join(names, ", "), prose(meaning))
		}
		b.WriteString("|===\n")
	}
	b.WriteString("\n")
}

// The reference of the commands is what the parser says today: a command
// or option added, renamed or removed fails this test until
// "go test ./docs -update" writes the reference again.
func TestCommandReference(t *testing.T) {
	p := flags.NewParser(&command.Commands{}, flags.Default)
	var b strings.Builder
	b.WriteString("// Generated by \"go test ./docs -update\" from the command line parser: do not edit.\n\n=== Commands\n\n")
	for _, c := range p.Commands() {
		reference(&b, c, "sidera "+c.Name)
	}
	got := strings.TrimRight(b.String(), "\n") + "\n"
	if strings.Contains(got, "\n| \n") {
		t.Error("an argument or option has no description: give it one in internal/command")
	}
	if *update {
		if err := os.WriteFile(filepath.FromSlash(commandsFile), []byte(got), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if want := read(t, commandsFile); got != want {
		t.Errorf("%s is stale: run go test ./docs -update", commandsFile)
	}
	if !strings.Contains(read(t, "manual.adoc"), "include::"+commandsFile+"[]") {
		t.Errorf("manual.adoc does not include %s", commandsFile)
	}
}

// settings are the names of the settings in s, nested ones as ssh.user.
func settings(s *pluginv1.Schema, prefix string) []string {
	var names []string
	for _, f := range s.GetFields() {
		n := prefix + f.GetName()
		names = append(names, n)
		if r := f.GetType().GetRecord(); r != nil {
			names = append(names, settings(r, n+".")...)
		}
	}
	return names
}

// Every setting of sidera.yaml is in the reference.
func TestSettingsNamed(t *testing.T) {
	text := read(t, "manual/29-reference.adoc")
	names := append(settings(config.Schema(), ""), "plugins", "sources")
	if len(names) < 10 {
		t.Fatalf("too few settings: %v", names)
	}
	for _, n := range names {
		if !strings.Contains(text, "`"+n+"`") {
			t.Errorf("the reference does not name the setting %s", n)
		}
	}
}

// sources is the text of the non-test files under dir with one of the
// extensions.
func sources(t *testing.T, dir string, exts ...string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasSuffix(path, "_test.go") || !slices.Contains(exts, filepath.Ext(path)) {
			return err
		}
		src, err := os.ReadFile(path)
		b.WriteString(strings.ReplaceAll(string(src), "\r\n", "\n"))
		b.WriteString("\n")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// Every exit status is in the table of the appendix on exit codes.
func TestExitCodesNamed(t *testing.T) {
	text := read(t, "manual/92-exit-codes.adoc")
	codes := regexp.MustCompile(`(?m)^\t[A-Z]\w* *= *(\d+)$`).FindAllStringSubmatch(sources(t, "../internal/exitcode", ".go"), -1)
	if len(codes) < 5 {
		t.Fatalf("too few exit codes found: %v", codes)
	}
	for _, c := range codes {
		if !regexp.MustCompile("(?m)^\\| `" + c[1] + "`").MatchString(text) {
			t.Errorf("the appendix on exit codes has no row for exit code %s", c[1])
		}
	}
}

// Every error kind the engine and its operations report is explained in
// the troubleshooting chapter: the kinds of the transport and the runtime,
// those of sdk.Errorf and those of sr_fail in the scriptlets.
func TestErrorKindsNamed(t *testing.T) {
	text := read(t, "manual/28-troubleshooting.adoc")
	src := sources(t, "../internal", ".go", ".sh") + sources(t, "../pkg/sdk", ".go")
	// the errors of notices are in no course: the pages have a sentence for each
	src = strings.Replace(src, sources(t, "../internal/serve/notice", ".go"), "", 1)
	kinds := map[string]bool{}
	for _, re := range []string{
		`\bKind\(\) string \{ return "([a-z_]+)" \}`,
		`\bKind[A-Z]\w*\s*=\s*"([a-z_]+)"`,
		`\bKind:\s*"([a-z_]+)"`,
		`\bkind, \w+\["state_unknown"\] = "([a-z_]+)"`, // stopped operations
		`\bsdk\.Errorf\("([a-z_]+)"`,
		`(?m)\bsr_fail\b.*" +([a-z_]+) *(?:;|\|\||$)`,
		`\$\{2:-([a-z_]+)\}`, // the kind of sr_fail when none is given
	} {
		for _, m := range regexp.MustCompile(re).FindAllStringSubmatch(src, -1) {
			kinds[m[1]] = true
		}
	}
	// the kinds of the errors a course sees, made in errorValue
	for _, m := range regexp.MustCompile(`(?m)^\s*kind = "([a-z_]+)"$`).FindAllStringSubmatch(read(t, "../internal/lang/values.go"), -1) {
		kinds[m[1]] = true
	}
	if len(kinds) < 15 {
		t.Fatalf("too few error kinds found: %v", kinds)
	}
	for k := range kinds {
		if !strings.Contains(text, "`"+k+"`") {
			t.Errorf("the troubleshooting chapter does not explain the error kind %s", k)
		}
	}
}

// codeName is a word of a text that is a name of the language: one with an
// underscore, or an operation.
var codeName = regexp.MustCompile(`(^|[\s(])((?:cmd|facts|file|http|json|local|pkg|service|system|user)\.[a-z_]+|[a-z_.]+\(\)|_?[a-z0-9]+_[a-z0-9_]+|_[a-z]+|[a-z_]+(?: = [A-Za-z"]+[a-z"]))([\s,.;:)]|$)`)

// names is prose with the names of the language as code.
func names(s string) string {
	s = prose(s)
	for range 2 { // two names side by side share the blank between them
		s = codeName.ReplaceAllString(s, "$1`$2`$3")
	}
	return s
}

// checkCalls compares every call of an operation in an example with the
// arguments that the operation takes.
func checkCalls(t *testing.T, name, example string, set *plugin.Set) {
	t.Helper()
	f, err := (&syntax.FileOptions{TopLevelControl: true}).Parse(name, example, 0)
	if err != nil {
		t.Errorf("%s: %v", name, err)
		return
	}
	syntax.Walk(f, func(n syntax.Node) bool {
		call, ok := n.(*syntax.CallExpr)
		if !ok {
			return true
		}
		dot, ok := call.Fn.(*syntax.DotExpr)
		if !ok {
			return true
		}
		ns, ok := dot.X.(*syntax.Ident)
		if !ok {
			return true
		}
		o := set.Operation(ns.Name + "." + dot.Name.Name)
		if o == nil {
			return true
		}
		given := map[string]bool{}
		for _, a := range call.Args {
			if kw, ok := a.(*syntax.BinaryExpr); ok && kw.Op == syntax.EQ {
				given[kw.X.(*syntax.Ident).Name] = true
			}
		}
		for _, in := range o.Desc.GetInput().GetFields() {
			if in.GetRequired() && !given[in.GetName()] {
				t.Errorf("%s: the example calls %s without %s", name, o.Name(), in.GetName())
			}
			delete(given, in.GetName())
		}
		for a := range given {
			if !strings.HasPrefix(a, "_") {
				t.Errorf("%s: the example gives %s to %s, which has no such argument", name, a, o.Name())
			}
		}
		return true
	})
}

// operationsFile is the reference of the std operations, generated from the
// registry of the embedded plugin.
const operationsFile = "manual/generated/operations.adoc"

// compareGenerated compares a generated chapter with its file, which -update
// writes, and checks that the manual has it.
func compareGenerated(t *testing.T, file, got string) {
	t.Helper()
	if *update {
		if err := os.WriteFile(filepath.FromSlash(file), []byte(got), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if want := read(t, file); got != want {
		t.Errorf("%s is stale: run go test ./docs -update", file)
	}
	if !strings.Contains(read(t, "manual.adoc"), "include::"+file+"[]") {
		t.Errorf("manual.adoc does not include %s", file)
	}
}

// builtinsFile is the reference of the builtins and of @std, generated from
// their documentation.
const builtinsFile = "manual/generated/builtins.adoc"

// moduleReference writes the functions and the attributes of a module under a
// heading; prefix comes before each name, as in "re.".
func moduleReference(t *testing.T, b *strings.Builder, title, prefix string, d *lang.ModuleDoc, set *plugin.Set) {
	t.Helper()
	fmt.Fprintf(b, "\n=== %s\n\n%s\n", title, codeBlocks(d.Text))
	if len(d.Constants) > 0 {
		b.WriteString("\n[cols=\"1,3\"]\n|===\n| Attribute | Type and meaning\n")
		for _, c := range d.Constants {
			fmt.Fprintf(b, "\n| `%s`\n| `%s` +\n%s\n", c.Name, cell(c.Type), prose(c.Doc))
		}
		b.WriteString("|===\n")
	}
	for _, f := range d.Functions {
		text := f.Text
		if i := strings.Index(text, "\n\nArgs:\n"); i >= 0 {
			text = text[:i]
		} else if i := strings.Index(text, "\n\nReturns:\n"); i >= 0 {
			text = text[:i]
		}
		fmt.Fprintf(b, "\n==== %s%s\n\n[source,python]\n----\n%s%s\n----\n\n%s\n", prefix, f.Name, prefix, f.Signature, names(text))
		if len(f.Args) > 0 {
			b.WriteString("\n[cols=\"1,3\"]\n|===\n| Parameter | Type and meaning\n")
			for _, a := range f.Args {
				fmt.Fprintf(b, "\n| `+%s+`\n| `%s` +\n%s\n", a.Name, cell(strings.ReplaceAll(a.Type, ",", ", ")), prose(a.Doc))
			}
			b.WriteString("|===\n")
		}
		if f.Returns != nil {
			fmt.Fprintf(b, "\n*Returns* `%s`: %s\n", f.Returns.Type, names(f.Returns.Doc))
		}
		if f.Fails != "" {
			fmt.Fprintf(b, "\n*Fails:* %s\n", names(f.Fails))
		}
		if f.Example != "" {
			fmt.Fprintf(b, "\n[source,python]\n----\n%s\n----\n", f.Example)
			checkCalls(t, prefix+f.Name, f.Example, set)
		}
	}
}

// codeBlocks is prose in which the indented lines of a docstring are code.
func codeBlocks(s string) string {
	parts := strings.Split(s, "\n\n")
	for i, p := range parts {
		if strings.HasPrefix(p, "  ") {
			parts[i] = "[source,python]\n----\n" + strings.ReplaceAll(strings.TrimPrefix(p, "  "), "\n  ", "\n") + "\n----"
			continue
		}
		parts[i] = names(p)
	}
	return strings.Join(parts, "\n\n")
}

// The reference of the builtins is what their documentation says today:
// "go test ./docs -update" writes it again.
func TestBuiltinReference(t *testing.T) {
	set, err := plugin.Embed(context.Background(), std.Plugin(std.Env{}), plugin.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer set.Close()
	docs, err := lang.Builtins()
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.WriteString("// Generated by \"go test ./docs -update\" from internal/lang/builtins and internal/lang/std: do not edit.\n")
	moduleReference(t, &b, "Without a namespace", "", docs.Course, set)
	for _, n := range slices.Sorted(maps.Keys(docs.Namespaces)) {
		moduleReference(t, &b, "`"+n+"`", n+".", docs.Namespaces[n], set)
	}
	for _, n := range slices.Sorted(maps.Keys(docs.Types)) {
		moduleReference(t, &b, "The value `"+n+"`", n+".", docs.Types[n], set)
	}
	moduleReference(t, &b, "Fleet files", "", docs.FleetFile, set)
	files, err := fs.Glob(lang.StdFS(), "*.star")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		src, err := fs.ReadFile(lang.StdFS(), f)
		if err != nil {
			t.Fatal(err)
		}
		d, _, err := lang.ReadDocs(f, src)
		if err != nil {
			t.Fatal(err)
		}
		moduleReference(t, &b, "`@std//"+f+"`", "", d, set)
	}
	compareGenerated(t, builtinsFile, b.String())
}

// fieldTable renders the fields of an operation; a field without a doc is
// reported by its name.
func fieldTable(b *strings.Builder, title string, fs []lang.Field, undocumented func(string)) {
	if len(fs) == 0 {
		return
	}
	fmt.Fprintf(b, "\n.%s\n[cols=\"1,3\"]\n|===\n| Name | Type and meaning\n", title)
	for _, f := range fs {
		if strings.TrimSpace(f.Doc) == "" {
			undocumented(f.Name)
		}
		doc := f.Doc
		if f.Default != "" {
			doc = strings.TrimSpace(doc + " (default " + f.Default + ")")
		}
		// a space after each comma lets a long type break across lines
		fmt.Fprintf(b, "\n| `%s`\n| `%s` +\n%s\n", f.Name, cell(strings.ReplaceAll(f.Type, ",", ", ")), prose(doc))
	}
	b.WriteString("|===\n")
}

// The reference of the std operations is what the registry says today: an
// operation, a field or a doc changed fails this test until
// "go test ./docs -update" writes the reference again, and every field has
// a doc.
func TestOperationReference(t *testing.T) {
	set, err := plugin.Embed(context.Background(), std.Plugin(std.Env{}), plugin.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer set.Close()
	ops := set.Operations()
	slices.SortFunc(ops, func(a, b *lang.Operation) int { return strings.Compare(a.Name(), b.Name()) })
	if len(ops) < 30 {
		t.Fatalf("only %d operations in std", len(ops))
	}
	var b strings.Builder
	b.WriteString("// Generated by \"go test ./docs -update\" from the registry of std: do not edit.\n")
	for _, o := range ops {
		d := o.Desc
		kind := strings.ToLower(strings.TrimPrefix(d.GetKind().String(), "OPERATION_KIND_"))
		traits := []string{kind, o.Effect()}
		if d.GetClaimed() {
			traits = append(traits, "as the author of its script says")
		}
		if d.GetChangesController() {
			traits = append(traits, "changes the controller")
		}
		if d.GetRequiresBecome() {
			traits = append(traits, "needs `_become`")
		}
		if d.GetHostConcurrent() {
			traits = append(traits, "may run next to other operations on a host")
		}
		if to := d.GetDefaultTimeout(); to != "" {
			traits = append(traits, "timeout "+to)
		}
		doc, problems := lang.ReadOperationDoc(o.Name(), d.GetDoc())
		for _, p := range problems {
			t.Errorf("line %d: %s", p.Line, p.Text)
		}
		fmt.Fprintf(&b, "\n=== %s\n\n%s\n\n_%s._\n\n%s\n", o.Name(), names(doc.Summary), strings.Join(traits, ", "), names(doc.Text))
		undocumented := func(name string) { t.Errorf("%s: %s has no doc", o.Name(), name) }
		fieldTable(&b, "Arguments", o.Inputs(), undocumented)
		fieldTable(&b, "Output", o.Outputs(), undocumented)
		if doc.Fails != "" {
			fmt.Fprintf(&b, "\n*Fails:* %s\n", names(doc.Fails))
		}
		fmt.Fprintf(&b, "\n[source,python]\n----\n%s\n----\n", doc.Example)
		if !strings.Contains(doc.Example, o.Name()+"(") {
			t.Errorf("%s: its example does not call it", o.Name())
		}
		checkCalls(t, o.Name(), doc.Example, set)
	}
	compareGenerated(t, operationsFile, b.String())
}

// ansibleFile has the differences to Ansible that are meant.
const ansibleFile = "manual/generated/ansible.adoc"

// The differences come from the comparison with Ansible, make compare, which
// fails when one of them is gone. Those that nobody has decided about are left
// out.
func TestAnsibleDifferences(t *testing.T) {
	var chapters []struct {
		Title               string
		Operations, Modules []string
		Differences         []struct {
			Why  string
			Open bool
		}
	}
	if err := yaml.Unmarshal([]byte(read(t, "../test/compare/differs.yaml")), &chapters); err != nil {
		t.Fatal(err)
	}
	quoted := func(names []string) string { return "`" + strings.Join(names, "`, `") + "`" }
	var b strings.Builder
	b.WriteString("// Generated by docs_test.go from test/compare/differs.yaml: go test ./docs -update\n")
	for _, c := range chapters {
		fmt.Fprintf(&b, "\n==== %s\n\nIn sidera %s, in Ansible %s.\n\n", c.Title, quoted(c.Operations), quoted(c.Modules))
		for _, d := range c.Differences {
			if !d.Open {
				fmt.Fprintf(&b, "* %s\n", strings.TrimSpace(d.Why))
			}
		}
	}
	compareGenerated(t, ansibleFile, b.String())
}

// language is the text of Part III.
func language(t *testing.T) string { return chapters(t, "manual/3*.adoc") }

// chapters is the text of the files that match the patterns.
func chapters(t *testing.T, patterns ...string) string {
	t.Helper()
	var b strings.Builder
	for _, p := range patterns {
		files, err := filepath.Glob(p)
		if err != nil || len(files) == 0 {
			t.Fatalf("nothing matches %s: %v", p, err)
		}
		for _, f := range files {
			b.WriteString(read(t, f) + "\n")
		}
	}
	return b.String()
}

// Every name a course or a test starts with, and every member of the
// modules among them, is named in Part III.
func TestBuiltinsNamed(t *testing.T) {
	text := code(language(t))
	var names []string
	for name, v := range lang.Predeclared("x_test.star") {
		names = append(names, name)
		if m, ok := v.(*starlarkstruct.Module); ok {
			for member := range m.Members {
				names = append(names, name+"."+member)
			}
		}
	}
	if len(names) < 30 {
		t.Fatalf("too few builtins: %v", names)
	}
	for _, n := range names {
		if !regexp.MustCompile(`(^|[^\w.])` + regexp.QuoteMeta(n) + `\b`).MatchString(text) {
			t.Errorf("Part III does not name the builtin %s", n)
		}
	}
}

// Every public function of the @std// modules is named in the chapter on
// modules, with the label that loads it.
func TestStdModulesNamed(t *testing.T) {
	text := read(t, "manual/36-modules-and-builtins.adoc")
	files, err := filepath.Glob("../internal/lang/std/*.star")
	if err != nil || len(files) == 0 {
		t.Fatalf("no @std// module: %v", err)
	}
	for _, f := range files {
		label := "@std//" + filepath.Base(f)
		if !strings.Contains(text, label) {
			t.Errorf("the chapter on modules does not name %s", label)
		}
		for _, m := range regexp.MustCompile(`(?m)^def ([a-z]\w*)\(`).FindAllStringSubmatch(read(t, f), -1) {
			if !strings.Contains(text, "`"+m[1]+"`") && !strings.Contains(text, "`"+m[1]+"(") && !strings.Contains(text, `"`+m[1]+`"`) {
				t.Errorf("the chapter on modules does not name %s of %s", m[1], label)
			}
		}
	}
}

// plugins is the code of Part IV, with the example plugin it includes.
func plugins(t *testing.T) string {
	t.Helper()
	return code(chapters(t, "manual/4*.adoc")) + chapters(t, "example/plugin/*.go", "example/plugin/*.sh", "example/notifier/*.go")
}

// named fails the test for each name that text does not have as a word.
func named(t *testing.T, text, where string, names []string) {
	t.Helper()
	if len(names) == 0 {
		t.Fatalf("nothing to look for in %s", where)
	}
	for _, n := range names {
		if !regexp.MustCompile(`(^|[^\w])` + regexp.QuoteMeta(n) + `($|[^\w])`).MatchString(text) {
			t.Errorf("%s does not name %s", where, n)
		}
	}
}

// exported is every exported name of the Go package in dir: its types,
// functions, variables and constants, and the fields and methods of its
// exported types.
func exported(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no Go file in %s: %v", dir, err)
	}
	var names []string
	add := func(n string) {
		if ast.IsExported(n) && !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if d.Recv != nil {
					recv := d.Recv.List[0].Type
					for {
						if s, ok := recv.(*ast.StarExpr); ok {
							recv = s.X
							continue
						}
						if i, ok := recv.(*ast.IndexListExpr); ok {
							recv = i.X
							continue
						}
						if i, ok := recv.(*ast.IndexExpr); ok {
							recv = i.X
							continue
						}
						break
					}
					if !ast.IsExported(recv.(*ast.Ident).Name) {
						continue
					}
				}
				add(d.Name.Name)
			case *ast.GenDecl:
				for _, sp := range d.Specs {
					switch sp := sp.(type) {
					case *ast.TypeSpec:
						add(sp.Name.Name)
						if !ast.IsExported(sp.Name.Name) {
							continue
						}
						if st, ok := sp.Type.(*ast.StructType); ok {
							for _, fl := range st.Fields.List {
								for _, n := range fl.Names {
									add(n.Name)
								}
							}
						}
					case *ast.ValueSpec:
						for _, n := range sp.Names {
							add(n.Name)
						}
					}
				}
			}
		}
	}
	return names
}

// Every exported name of the SDK and its conformance harness is in Part IV.
func TestSDKNamed(t *testing.T) {
	text := plugins(t)
	named(t, text, "Part IV", exported(t, "../pkg/sdk"))
	named(t, text, "Part IV", exported(t, "../pkg/sdk/sdktest"))
}

// Every option of the sidera struct tag is in the chapter on schemas.
func TestTagOptionsNamed(t *testing.T) {
	src := read(t, "../pkg/sdk/codec.go")
	start := strings.Index(src, "func parseTag(")
	if start < 0 {
		t.Fatal("no parseTag in codec.go")
	}
	end := strings.Index(src[start:], "\n}\n")
	var options []string
	for _, m := range regexp.MustCompile(`case "(\w+)":`).FindAllStringSubmatch(src[start:start+end], -1) {
		options = append(options, m[1])
	}
	named(t, code(read(t, "manual/44-schemas.adoc")), "the chapter on schemas", options)
}

// Every kind of the protocol's types is in the chapter on schemas.
func TestSchemaKindsNamed(t *testing.T) {
	var kinds []string
	proto := read(t, "../pkg/plugin/v1/plugin.proto")
	start := strings.Index(proto, "\nenum Kind {")
	if start < 0 {
		t.Fatal("no enum Kind in plugin.proto")
	}
	end := strings.Index(proto[start:], "\n}")
	for _, m := range regexp.MustCompile(`\bKIND_([A-Z]+) = \d+;`).FindAllStringSubmatch(proto[start:start+end], -1) {
		if m[1] != "UNSPECIFIED" {
			kinds = append(kinds, strings.ToLower(m[1]))
		}
	}
	named(t, code(read(t, "manual/44-schemas.adoc")), "the chapter on schemas", kinds)
}

// Every service of the protocol, and every call of each, is in the chapter
// on the model.
func TestRPCsNamed(t *testing.T) {
	var names []string
	for _, m := range regexp.MustCompile(`(?m)^\s*(?:service|rpc) (\w+)`).FindAllStringSubmatch(read(t, "../pkg/plugin/v1/plugin.proto"), -1) {
		names = append(names, m[1])
	}
	named(t, code(read(t, "manual/41-the-model.adoc")), "the chapter on the model", names)
}

// Every public function of srlib is in the chapter on hosts.
func TestSrlibNamed(t *testing.T) {
	var names []string
	for _, m := range regexp.MustCompile(`(?m)^(sr_[a-z]\w*)\(\)`).FindAllStringSubmatch(read(t, "../internal/remote/sh/srlib.sh"), -1) {
		names = append(names, m[1])
	}
	named(t, code(read(t, "manual/45-on-the-host.adoc")), "the chapter on hosts", names)
}

const packagesFile = "manual/generated/packages.adoc"

// packages is every Go package of cmd, internal and pkg, by directory from
// the root, with the synopsis of its doc comment ("" when it has none).
func packages(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, top := range []string{"cmd", "internal", "pkg"} {
		err := filepath.WalkDir(filepath.Join("..", top), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && d.Name() == "testdata" {
				return filepath.SkipDir
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			dir := filepath.ToSlash(filepath.Dir(strings.TrimPrefix(path, ".."+string(filepath.Separator))))
			f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.PackageClauseOnly|parser.ParseComments)
			if err != nil {
				return err
			}
			if _, seen := out[dir]; !seen {
				out[dir] = ""
			}
			if f.Doc != nil && out[dir] == "" {
				out[dir] = new(doc.Package).Synopsis(f.Doc.Text())
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return out
}

// The table of packages is generated from their doc comments; every package
// has one.
func TestPackageReference(t *testing.T) {
	pkgs := packages(t)
	var b strings.Builder
	b.WriteString("// Generated by TestPackageReference (go test ./docs -update): do not edit.\n\n")
	b.WriteString("[cols=\"2,5\"]\n|===\n| Package | What it is\n")
	for _, dir := range slices.Sorted(maps.Keys(pkgs)) {
		if pkgs[dir] == "" {
			t.Errorf("package %s has no doc comment", dir)
		}
		fmt.Fprintf(&b, "\n| `%s`\n| %s\n", dir, prose(pkgs[dir]))
	}
	b.WriteString("|===\n")
	if *update {
		if err := os.WriteFile(packagesFile, []byte(b.String()), 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	if read(t, packagesFile) != b.String() {
		t.Errorf("%s is stale: run go test ./docs -update", packagesFile)
	}
}

// Every environment variable that sidera reads is in the appendix on the
// environment.
func TestEnvironmentNamed(t *testing.T) {
	var names []string
	add := func(n string) {
		if !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	getenv := regexp.MustCompile(`os\.(?:Getenv|LookupEnv)\("([A-Z][A-Z0-9_]*)"\)`)
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && (d.Name() == "testdata" || d.Name() == "lab" || strings.HasPrefix(d.Name(), ".") && d.Name() != ".."):
			return filepath.SkipDir
		case d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go"):
			return nil
		}
		b, err := os.ReadFile(path) //nolint:gosec // the repository's own sources
		if err != nil {
			return err
		}
		for _, m := range getenv.FindAllSubmatch(b, -1) {
			add(string(m[1]))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// cmd/sidera builds the names of its own log and profile settings
	for _, m := range regexp.MustCompile(`prefix \+ "(_[A-Z_]+)"`).FindAllStringSubmatch(sources(t, "../cmd/sidera", ".go"), -1) {
		add("SIDERA" + m[1])
	}
	add("SIDERA_DOTENV")              // metadata.DotEnvVarName, set at link time
	add(sdk.Handshake.MagicCookieKey) // what a plugin is started with
	if len(names) < 8 {
		t.Fatalf("too few environment variables found: %v", names)
	}
	named(t, code(read(t, "manual/91-environment.adoc")), "the appendix on the environment", names)
}

// Every word of sidera's star journey (spec §13, Names) is in the glossary.
func TestGlossaryNamed(t *testing.T) {
	spec := read(t, "../.specs/sidera-core-engine.md")
	start := strings.Index(spec, "### Names")
	if start < 0 {
		t.Fatal("no Names in the spec")
	}
	var words []string
	for _, m := range regexp.MustCompile(`(?m)^\| \*\*(\w+)\*\* \|`).FindAllStringSubmatch(spec[start:], -1) {
		words = append(words, m[1])
	}
	words = append(words, "run")
	text := read(t, "manual/93-glossary.adoc")
	for _, w := range words {
		if !regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(w) + `::`).MatchString(text) {
			t.Errorf("the glossary has no entry for %s", w)
		}
	}
}

// Every file or package of the repository that Part V names exists.
func TestCodePathsExist(t *testing.T) {
	paths := regexp.MustCompile(`(?:^|[^\w/.])((?:cmd|internal|pkg)/[\w./-]*\w)`).FindAllStringSubmatch(code(chapters(t, "manual/5*.adoc")), -1)
	if len(paths) < 10 {
		t.Fatalf("too few paths found: %v", paths)
	}
	for _, m := range paths {
		if _, err := os.Stat(filepath.Join("..", m[1])); err != nil {
			t.Errorf("Part V names %s, which does not exist", m[1])
		}
	}
}

// TestDocumentedExample checks the manual's example of a documented module as
// sidera module show --strict does.
func TestDocumentedExample(t *testing.T) {
	src, err := os.ReadFile("example/documented.star")
	if err != nil {
		t.Fatal(err)
	}
	if _, problems, err := lang.ReadDocs("documented.star", src); err != nil || len(problems) > 0 {
		t.Errorf("%v %v", problems, err)
	}
}

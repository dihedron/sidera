package lang

import (
	"embed"
	"fmt"
	"io/fs"
	"path"
	"strings"
	"sync"
)

// The documentation of what a module has without loading it is Starlark that
// nothing runs, one file for each namespace, and in types/ one for each type
// of value (.specs/sidera-language-server.md §2).
//
//go:embed builtins/*.star builtins/types/*.star
var builtinFiles embed.FS

// BuiltinDocs is the documentation of the builtins.
type BuiltinDocs struct {
	// Course is what every module has, without a namespace.
	Course *ModuleDoc
	// FleetFile is what a fleet file has.
	FleetFile *ModuleDoc
	// Namespaces are log, re and the like, and mock and assert of test files.
	Namespaces map[string]*ModuleDoc
	// Types are the methods and the attributes of the types of values, by the
	// names that the documentation has for them; attributes are Constants.
	Types map[string]*ModuleDoc
}

// Builtins reads the documentation of the builtins, once.
var Builtins = sync.OnceValues(readBuiltins)

// readBuiltins reads the embedded files. A malformed file is an error, which
// a test of this package would have found.
func readBuiltins() (*BuiltinDocs, error) {
	out := &BuiltinDocs{Namespaces: map[string]*ModuleDoc{}, Types: map[string]*ModuleDoc{}}
	err := fs.WalkDir(builtinFiles, "builtins", func(file string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		src, err := builtinFiles.ReadFile(file)
		if err != nil {
			return err
		}
		doc, problems, err := ReadDocs(file, src)
		if err != nil {
			return err
		}
		if len(problems) > 0 {
			return fmt.Errorf("%s:%d: %s", file, problems[0].Line, problems[0].Text)
		}
		for i, c := range doc.Constants { // an attribute is "type: text"
			typ, text, _ := strings.Cut(c.Doc, ": ")
			if err := checkDocType(typ); err != nil || text == "" {
				return fmt.Errorf("%s: %s: want \"type: what it is\" above it, got %q", file, c.Name, c.Doc)
			}
			doc.Constants[i].Type, doc.Constants[i].Doc = typ, text
		}
		switch name := strings.TrimSuffix(path.Base(file), ".star"); {
		case path.Base(path.Dir(file)) == "types":
			out.Types[name] = doc
		case name == "course":
			out.Course = doc
		case name == "fleetfile":
			out.FleetFile = doc
		default:
			out.Namespaces[name] = doc
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("documentation of the builtins: %w", err)
	}
	return out, nil
}

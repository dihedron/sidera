package lang

import (
	"fmt"
	"io"
	"os"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"

	"github.com/dihedron/sidera/internal/fleet"
)

// LoadFleet builds the fleet from fleet.star files, merged in
// order (spec §5). A fleet file sees only host(), group(), secret() and
// struct(); it cannot load modules or run operations.
func LoadFleet(files []string, maxSteps uint64) (*fleet.Fleet, error) {
	return LoadFleetSources(files, maxSteps, nil)
}

// PluginSource is the prefix of a fleet source that a plugin lists.
const PluginSource = "plugin:"

// LoadFleetSources is LoadFleet for sources that are files or
// "plugin:NAME"; list adds the hosts of plugin NAME.
func LoadFleetSources(sources []string, maxSteps uint64, list func(b *fleet.Builder, plugin string) error) (*fleet.Fleet, error) {
	if maxSteps == 0 {
		maxSteps = DefaultMaxSteps
	}
	b := fleet.NewBuilder()
	for _, file := range sources {
		if name, ok := strings.CutPrefix(file, PluginSource); ok {
			if list == nil {
				return nil, fmt.Errorf("fleet %s: no plugins here", file)
			}
			if err := list(b, name); err != nil {
				return nil, fmt.Errorf("fleet %s: %w", file, err)
			}
			continue
		}
		if err := addFleet(b, file, maxSteps); err != nil {
			return nil, err
		}
	}
	return b.Build()
}

// addFleet adds the hosts and the groups of a fleet file to b. A file that
// ends in .json is data; any other is a Starlark program, which sees host,
// group, struct and secret only, cannot load modules and has maxSteps steps
// to end.
func addFleet(b *fleet.Builder, file string, maxSteps uint64) error {
	f, err := os.Open(file) //nolint:gosec // the operator names the fleet
	if err != nil {
		return fmt.Errorf("fleet: %w", err)
	}
	defer func() { _ = f.Close() }()
	src, err := io.ReadAll(io.LimitReader(f, MaxModuleSize+1))
	if err != nil {
		return fmt.Errorf("fleet %s: %w", file, err)
	}
	if len(src) > MaxModuleSize {
		return fmt.Errorf("fleet %s: larger than %d bytes", file, MaxModuleSize)
	}
	if strings.HasSuffix(file, ".json") {
		if err := b.AddJSON(src); err != nil {
			return fmt.Errorf("fleet %s: %w", file, err)
		}
		return nil
	}
	predeclared := starlark.StringDict{
		"struct": starlark.NewBuiltin("struct", starlarkstruct.Make),
		"secret": starlark.NewBuiltin("secret", builtinSecret),
		"host": starlark.NewBuiltin("host", func(_ *starlark.Thread, fn *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			spec, err := hostSpec(fn.Name(), args, kwargs)
			if err != nil {
				return nil, err
			}
			if err := b.AddHost(spec); err != nil {
				return nil, err
			}
			return starlark.None, nil
		}),
		"group": starlark.NewBuiltin("group", func(_ *starlark.Thread, fn *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			var (
				name   string
				vars   *starlark.Dict
				access access
			)
			if err := starlark.UnpackArgs(fn.Name(), args, kwargs, append([]any{"name", &name, "vars?", &vars}, access.args()...)...); err != nil {
				return nil, err
			}
			var m map[string]any
			if vars != nil {
				v, err := FromStarlark(vars, KeepSecrets)
				if err != nil {
					return nil, fmt.Errorf("%s: vars%w", fn.Name(), prefixed(err))
				}
				m = v.(map[string]any)
			}
			a, err := access.Access()
			if err != nil {
				return nil, fmt.Errorf("%s: %w", fn.Name(), err)
			}
			if err := b.AddGroup(name, m, a); err != nil {
				return nil, err
			}
			return starlark.None, nil
		}),
	}
	thr := &starlark.Thread{
		Name: "fleet " + file,
		Load: func(*starlark.Thread, string) (starlark.StringDict, error) {
			return nil, fmt.Errorf("a fleet file cannot load modules")
		},
		Print: func(*starlark.Thread, string) {},
	}
	thr.SetMaxExecutionSteps(maxSteps)
	if _, err := starlark.ExecFileOptions(fileOptions, thr, file, src, predeclared); err != nil {
		return fmt.Errorf("fleet: %w", located(err))
	}
	return nil
}

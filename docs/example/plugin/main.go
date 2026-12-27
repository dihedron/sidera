// Command sidera-example is the plugin of the sidera Manual's Part IV: one
// operation, example.line, that ensures that a file has a line.
package main

// tag::code[]
import (
	_ "embed"

	"github.com/dihedron/sidera/pkg/sdk"
)

// The scriptlets run on the host, through the engine.
var (
	//go:embed check.sh
	checkScript string
	//go:embed apply.sh
	applyScript string
)

// LineIn is what a course passes; the tags make the schema.
type LineIn struct {
	Path sdk.Path `sidera:"path,required" doc:"the file, made if missing"`
	Line string   `sidera:"line,required" doc:"the line it must have"`
}

// LineOut is what the operation gives back.
type LineOut struct {
	SHA256 string `sidera:"sha256,known_after_apply" doc:"the checksum of the file"`
}

// line looks before it writes: Check finds out whether a change is due,
// Apply makes it.
var line = sdk.TargetOp[LineIn, LineOut]{
	Name:   "line",
	Doc:    "Make sure a file has a line",
	Effect: sdk.Ensures,
	Check: func(ctx sdk.Ctx, h sdk.Host, in LineIn) (sdk.Plan[LineOut], error) {
		out, err := h.Exec(ctx, sdk.Script{Name: "line check", Text: checkScript,
			Args: []string{string(in.Path), in.Line}})
		if err != nil {
			return sdk.Plan[LineOut]{}, err
		}
		if err := out.Err(); err != nil {
			return sdk.Plan[LineOut]{}, err
		}
		return sdk.Plan[LineOut]{Changed: out.Changed(), Diff: out.Diff(),
			Out: LineOut{SHA256: out.Get("sha256")}}, nil
	},
	Apply: func(ctx sdk.Ctx, h sdk.Host, in LineIn, _ sdk.Plan[LineOut]) (LineOut, error) {
		out, err := h.Exec(ctx, sdk.Script{Name: "line apply", Text: applyScript,
			Args: []string{string(in.Path), in.Line}})
		if err != nil {
			return LineOut{}, err
		}
		if err := out.Err(); err != nil {
			return LineOut{}, err
		}
		return LineOut{SHA256: out.Get("sha256")}, nil
	},
}

// plugin is what the binary exports.
func plugin() *sdk.Plugin {
	return &sdk.Plugin{
		Name: "example", Version: "1.0.0", Sidera: "[0.13.0,)", Doc: "The example of the sidera Manual",
		Namespaces: []sdk.Namespace{{Name: "example", Operations: []sdk.Operation{line}}},
	}
}

func main() { sdk.Serve(plugin()) }

// end::code[]

package course

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/dihedron/sidera/internal/command/state"
	"github.com/dihedron/sidera/internal/config"
	"github.com/dihedron/sidera/internal/durability"
	"github.com/dihedron/sidera/internal/durability/dbos"
	"github.com/dihedron/sidera/internal/event"
	"github.com/dihedron/sidera/internal/fleet"
	"github.com/dihedron/sidera/internal/lang"
	"github.com/dihedron/sidera/internal/logbook"
	"github.com/dihedron/sidera/internal/plugin"
	"github.com/dihedron/sidera/internal/redact"
	"github.com/dihedron/sidera/internal/remote"
)

// header is what a run records of itself, to be started again as it was. It
// is sealed; masked parameters are named only.
type header struct {
	Course    string            `json:"course"` // relative to the project
	Entry     string            `json:"entry"`
	Now       time.Time         `json:"now"`
	Secret    []byte            `json:"secret"` // of the keys of calls
	Params    map[string]string `json:"params,omitempty"`
	Masked    []string          `json:"masked,omitempty"`
	Fleet     []string          `json:"fleet,omitempty"` // --fleet
	Limit     string            `json:"limit,omitempty"`
	MaxSteps  uint64            `json:"max_steps"`
	Forks     int               `json:"forks"`
	Timeout   time.Duration     `json:"timeout"`
	OpTimeout time.Duration     `json:"op_timeout"`
	AcceptNew bool              `json:"accept_new,omitempty"`
	NoLease   bool              `json:"no_lease,omitempty"`
	// Is is what must not change: name -> hash or version.
	Is map[string]string `json:"is"`
}

// binding is what a resumed run must find unchanged.
func binding(root string, l *lang.Loader, inv *fleet.Fleet) (map[string]string, error) {
	is := map[string]string{"sidera": version(), "DBOS": dbos.Version(), "the shell library": remote.LibHash}
	for label, sum := range l.Hashes() {
		is["module "+label] = sum
	}
	lock, err := os.ReadFile(filepath.Join(root, plugin.Lockfile)) //nolint:gosec // the project's own lockfile
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	hosts, err := json.Marshal(inv.Describe()) //nolint:gosec // passwords are references there, and only the hash is kept
	if err != nil {
		return nil, err
	}
	for name, b := range map[string][]byte{plugin.Lockfile: lock, "the fleet": hosts} {
		sum := sha256.Sum256(b)
		is[name] = hex.EncodeToString(sum[:])
	}
	return is, nil
}

// changed names what differs between two bindings.
func changed(was, is map[string]string) []string {
	var out []string
	for name, v := range was {
		if is[name] != v {
			out = append(out, name)
		}
	}
	for name := range is {
		if _, ok := was[name]; !ok {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// durable opens the database for the run, or checks that a resumed one is
// still what it was. It is nil without a database.
func (c *Apply) durable(ctx context.Context, red *redact.Redactor, l *lang.Loader, inv *fleet.Fleet, cfg *config.Config, root, runID, file, entry string, params map[string]string) (*dbos.Store, error) {
	if c.database == nil {
		return nil, nil
	}
	is, err := binding(root, l, inv)
	if err != nil {
		return nil, err
	}
	if c.resumed != nil {
		if d := changed(c.resumed.head.Is, is); len(d) > 0 {
			return nil, fmt.Errorf("the run cannot be resumed, only started anew: changed since it started: %s", strings.Join(d, ", "))
		}
		return c.resumed.store, nil
	}
	h := header{
		Entry: entry, Now: c.now, Secret: c.secret, Limit: c.Limit, MaxSteps: c.MaxSteps, Forks: cfg.Forks, Timeout: cfg.Timeout, OpTimeout: cfg.OpTimeout,
		AcceptNew: c.AcceptNew, NoLease: c.NoLease, Params: map[string]string{}, Is: is,
	}
	if h.Course, err = fromRoot(root, file); err != nil {
		return nil, err
	}
	for _, f := range c.Fleet {
		if !strings.HasPrefix(f, lang.PluginSource) {
			if f, err = fromRoot(root, f); err != nil {
				return nil, err
			}
		}
		h.Fleet = append(h.Fleet, f)
	}
	for k, v := range params {
		if red.Field(k, v) != v {
			h.Masked = append(h.Masked, k)
			continue
		}
		h.Params[k] = v
	}
	slices.Sort(h.Masked)
	b, err := json.Marshal(h) //nolint:gosec // the store seals it
	if err != nil {
		return nil, err
	}
	return dbos.Start(ctx, *c.database, runID, b)
}

// whole counts the clean-up of a run as part of it: a run cut short during
// that goes on with it, as its end is not recorded yet.
type whole struct {
	durability.Durability
	finish func()
}

// Run runs main, then finish, unless the run was interrupted.
func (w whole) Run(ctx context.Context, s durability.RunSpec, main func(context.Context) (durability.Value, error)) (durability.Value, error) {
	return w.Durability.Run(ctx, s, func(ctx context.Context) (durability.Value, error) {
		v, err := main(ctx)
		if ctx.Err() == nil {
			w.finish()
		}
		return v, err
	})
}

func fromRoot(root, file string) (string, error) {
	abs, err := filepath.Abs(file)
	if err != nil {
		return "", err
	}
	if root, err = filepath.Abs(root); err != nil {
		return "", err
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil {
		return "", err
	}
	return filepath.ToSlash(rel), nil
}

// Resume goes on with a run that stopped.
type Resume struct {
	state.Option
	Modules
	Rerun    bool     `long:"rerun-inflight" description:"Run again the operations that were cut short and are not safe to repeat"`
	Params   []string `short:"p" long:"param" description:"A masked parameter of the run, which the database does not hold; repeatable" value-name:"NAME=VALUE"`
	Dir      string   `long:"dir" value-name:"DIR" description:"Directory of the logbook" default:".sidera/runs"`
	Output   string   `long:"output" short:"o" description:"Rendering: human, plain or json (default: human on a terminal, plain elsewhere)" choice:"human" choice:"plain" choice:"json"`
	Detailed bool     `long:"detailed-exitcode" description:"Exit 2 when the run succeeded and changed something"`
	Args     struct {
		RunID string `positional-arg-name:"RUN_ID" description:"The run, as logbook list names it" required:"yes"`
	} `positional-args:"yes" required:"yes"`
}

// Execute resumes the run; the exit status is that of course apply.
func (c *Resume) Execute([]string) error {
	if !event.ValidRunID(c.Args.RunID) {
		return usage(fmt.Errorf("invalid run ID %q", c.Args.RunID))
	}
	given, err := parseParams(c.Params)
	if err != nil {
		return usage(err)
	}
	root, err := plugin.Root(".")
	if err != nil {
		return usage(err)
	}
	cfg, err := config.Load(root)
	if err != nil {
		return usage(err)
	}
	ctx := context.Background()
	database, err := c.Resolve(ctx, root, cfg, true)
	if err != nil {
		return usage(err)
	}
	store, b, err := dbos.Resume(ctx, database, c.Args.RunID, c.Rerun)
	if err != nil {
		if in := (*dbos.InFlightError)(nil); errors.As(err, &in) {
			err = fmt.Errorf("%w\nlook at them, then go on with --rerun-inflight, which does them again", err)
		}
		return usage(err)
	}
	defer func() { _ = store.Close() }() // closed by the run, unless it is refused first
	var h header
	if err := json.Unmarshal(b, &h); err != nil {
		return usage(fmt.Errorf("the header of the run: %w", err))
	}
	for _, name := range h.Masked {
		if _, ok := given[name]; !ok {
			return usage(fmt.Errorf("the database does not hold the masked parameter %s: give it with -p %s=VALUE", name, name))
		}
	}
	for name := range given {
		if !slices.Contains(h.Masked, name) {
			return usage(fmt.Errorf("-p %s: a resumed run keeps its parameters, and this one is not masked", name))
		}
	}
	for k, v := range h.Params {
		given[k] = v
	}
	a := Apply{
		Sources: Sources{Limit: h.Limit, MaxSteps: h.MaxSteps}, Modules: c.Modules, Option: c.Option,
		AcceptNew: h.AcceptNew, NoLease: h.NoLease, Dir: c.Dir, Output: c.Output, Detailed: c.Detailed,
		now: h.Now, secret: h.Secret, database: &database, resumed: &resumed{store: store, head: h},
	}
	for _, f := range h.Fleet {
		if !strings.HasPrefix(f, lang.PluginSource) {
			f = filepath.Join(root, filepath.FromSlash(f))
		}
		a.Fleet = append(a.Fleet, f)
	}
	cfg.Forks, cfg.Timeout, cfg.OpTimeout = h.Forks, h.Timeout, h.OpTimeout
	rec, err := logbook.Resume(c.Dir, c.Args.RunID)
	if err != nil {
		return err
	}
	return a.start(cfg, rec, root, c.Args.RunID, filepath.Join(root, filepath.FromSlash(h.Course)), h.Entry, given)
}

// resumed is the earlier part of a run.
type resumed struct {
	store *dbos.Store
	head  header
}

// interrupted is the error of a run that can go on.
func (c *Apply) interrupted(runID string, err error) error {
	more := ""
	if c.Dir != ".sidera/runs" {
		more = " --dir " + c.Dir
	}
	if c.State != "" {
		more += " --state URL"
	}
	return fmt.Errorf("the run stopped before its end: %w\nresume it with: sidera course resume %s%s", err, runID, more)
}

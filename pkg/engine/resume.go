package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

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
func (r *running) durable(ctx context.Context, red *redact.Redactor, l *lang.Loader, inv *fleet.Fleet) (*dbos.Store, error) {
	if r.database == nil {
		return nil, nil
	}
	is, err := binding(r.root, l, inv)
	if err != nil {
		return nil, err
	}
	if r.resumed != nil {
		if d := changed(r.resumed.head.Is, is); len(d) > 0 {
			return nil, fmt.Errorf("the run cannot be resumed, only started anew: changed since it started: %s", strings.Join(d, ", "))
		}
		return r.resumed.store, nil
	}
	h := header{
		Entry: r.spec.Entry, Now: r.now, Secret: r.secret, Limit: r.spec.Limit, MaxSteps: r.o.MaxSteps, Forks: r.cfg.Forks, Timeout: r.cfg.Timeout, OpTimeout: r.cfg.OpTimeout,
		AcceptNew: r.spec.AcceptNewHostKeys, NoLease: r.spec.NoLease, Params: map[string]string{}, Is: is,
	}
	if h.Course, err = fromRoot(r.root, r.spec.File); err != nil {
		return nil, err
	}
	for _, f := range r.spec.Fleet {
		if !strings.HasPrefix(f, lang.PluginSource) {
			if f, err = fromRoot(r.root, f); err != nil {
				return nil, err
			}
		}
		h.Fleet = append(h.Fleet, f)
	}
	for k, v := range r.spec.Params {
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
	return dbos.Start(ctx, *r.database, r.id, b)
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

// fromRoot is the path of file as seen from root, with slashes.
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

// Resume goes on with a run that was interrupted.
type Resume struct {
	RunID string
	// RerunInFlight runs again the operations that were cut short and are not
	// safe to repeat (InFlightError).
	RerunInFlight bool
	// Params are the masked parameters of the run, which the database does not
	// hold. Another may be there only with the value that it had.
	Params       map[string]string
	Logbook      Logbook // these as in Run
	Dir          string
	SSHAgent     string
	Events       func(context.Context, Event) error
	EventTimeout time.Duration
	Approve      func(context.Context, Question) (Answer, error)
	// Answer answers the question that the run waits with. If it names no Step,
	// a run that does not wait is refused (ErrNotWaiting), so that nobody
	// answers what they were not asked. If it does, it is for that question
	// alone, and is not used when the run is past it already.
	Answer *Answer
}

// Resume goes on with a run of the project, on this controller or on another.
// It answers as Run does.
func (p *Project) Resume(ctx context.Context, o Resume) (*Result, error) {
	if !event.ValidRunID(o.RunID) {
		return nil, usage(fmt.Errorf("invalid run ID %q", o.RunID))
	}
	cfg, err := p.config()
	if err != nil {
		return nil, err
	}
	database, err := p.database(ctx, cfg)
	if err != nil {
		return nil, usage(err)
	}
	store, b, err := dbos.Resume(ctx, database, o.RunID, o.RerunInFlight)
	if err != nil {
		return nil, usage(err)
	}
	defer func() { _ = store.Close() }() // closed by the run, unless it is refused first
	var h header
	if err := json.Unmarshal(b, &h); err != nil {
		return nil, usage(fmt.Errorf("the header of the run: %w", err))
	}
	answer := o.Answer
	if answer != nil && answer.Step == "" {
		at, name := store.Last()
		if name != lang.ApproveAsked {
			return nil, usage(ErrNotWaiting)
		}
		a := *answer
		a.Step = at.String()
		answer = &a
	}
	params := map[string]string{}
	for _, name := range h.Masked {
		v, ok := o.Params[name]
		if !ok {
			return nil, usage(fmt.Errorf("the database does not hold the masked parameter %s: give it with -p %s=VALUE", name, name))
		}
		params[name] = v
	}
	for name, v := range o.Params {
		if was, ok := h.Params[name]; !slices.Contains(h.Masked, name) && (!ok || was != v) {
			return nil, usage(fmt.Errorf("-p %s: a resumed run keeps its parameters, and this one is not masked", name))
		}
	}
	maps.Copy(params, h.Params)
	again := *p
	again.o.MaxSteps = h.MaxSteps
	r := &running{
		Project: &again, cfg: cfg, id: o.RunID, now: h.Now, secret: h.Secret, database: &database, resumed: &resumed{store: store, head: h}, answer: answer,
		spec: Run{
			File: filepath.Join(p.root, filepath.FromSlash(h.Course)), Entry: h.Entry, Mode: Apply, Params: params, Limit: h.Limit,
			AcceptNewHostKeys: h.AcceptNew, NoLease: h.NoLease, Logbook: o.Logbook, Dir: o.Dir, SSHAgent: o.SSHAgent, Events: o.Events, EventTimeout: o.EventTimeout, Approve: o.Approve,
		},
	}
	r.defaults()
	for _, f := range h.Fleet {
		if !strings.HasPrefix(f, lang.PluginSource) {
			f = filepath.Join(p.root, filepath.FromSlash(f))
		}
		r.spec.Fleet = append(r.spec.Fleet, f)
	}
	cfg.Forks, cfg.Timeout, cfg.OpTimeout = h.Forks, h.Timeout, h.OpTimeout
	return r.start(ctx, logbook.Resume)
}

// resumed is the earlier part of a run.
type resumed struct {
	store *dbos.Store
	head  header
}

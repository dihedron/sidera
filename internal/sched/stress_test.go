package sched

import (
	"context"
	"fmt"
	"hash/fnv"
	"math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dihedron/sidera/internal/durability"
	"github.com/dihedron/sidera/internal/fleet"
)

// node is one step of a generated program.
type node struct {
	kind     int // 0 op, 1 parallel, 2 serial, 3 spawn
	site     string
	hosts    []int
	shared   bool
	limit    int
	failFast bool
	children []*node
}

func gen(r *rand.Rand, depth, nhosts int, seq *int) []*node {
	var out []*node
	for range 1 + r.IntN(3) {
		*seq++
		n := &node{kind: r.IntN(4), site: fmt.Sprintf("gen.star:%d", *seq), shared: r.IntN(4) == 0}
		if depth == 0 {
			n.kind = 0
		}
		for h := range nhosts {
			if r.IntN(2) == 0 {
				n.hosts = append(n.hosts, h)
			}
		}
		n.limit = r.IntN(3)
		n.failFast = r.IntN(3) == 0
		if n.kind != 0 {
			n.children = gen(r, depth-1, nhosts, seq)
		}
		out = append(out, n)
	}
	return out
}

// checker watches the limits while a generated program runs.
type checker struct {
	forks   int
	active  atomic.Int32
	mu      sync.Mutex
	onHost  map[string]int
	worst   int32
	clashes int
	fanouts int
	badOrd  int
}

func (c *checker) op(h *fleet.Host, shared bool, jitter time.Duration) func(context.Context) (any, error) {
	return func(context.Context) (any, error) {
		n := c.active.Add(1)
		c.mu.Lock()
		c.worst = max(c.worst, n)
		if h != nil && !shared {
			c.onHost[h.Name]++
			if c.onHost[h.Name] > 1 {
				c.clashes++
			}
		}
		c.mu.Unlock()
		time.Sleep(jitter)
		c.mu.Lock()
		if h != nil && !shared {
			c.onHost[h.Name]--
		}
		c.mu.Unlock()
		c.active.Add(-1)
		return nil, nil
	}
}

func fails(id string, pos int, rate uint32) bool {
	f := fnv.New32a()
	_, _ = fmt.Fprintf(f, "%s:%d", id, pos) // a hash does not fail
	return f.Sum32()%100 < rate
}

// interp runs nodes as task tk would: ops in order, an op that fails ends
// the body, fan-outs and joins tolerate every failure unless strict.
type interp struct {
	all    []*fleet.Host
	c      *checker
	rate   uint32
	strict bool // use the nodes' fail_fast and max_fail 0
	jitter func() time.Duration
	trace  sync.Map // task ID -> outcome summary
}

func (in *interp) run(ctx context.Context, tk *Task, h *fleet.Host, nodes []*node) error {
	pos := 0
	for _, n := range nodes {
		set := in.set(n.hosts)
		body := func(ctx context.Context, tk *Task, h *fleet.Host) (any, error) {
			return nil, in.run(ctx, tk, h, n.children)
		}
		allow := Threshold{Percent: 100}
		if in.strict {
			allow = Threshold{}
		}
		switch n.kind {
		case 0:
			if fails(tk.ID(), pos, in.rate) {
				return fmt.Errorf("%s:%d: injected failure", tk.ID(), pos)
			}
			pos++
			if _, err := tk.Op(ctx, Call{Host: h, Op: "gen.op", Shared: n.shared}, in.c.op(h, n.shared, in.jitter())); err != nil {
				return err
			}
		case 1, 2:
			var f Fanout
			var err error
			if n.kind == 1 {
				f, err = tk.Parallel(ctx, n.site, set, body, Policy{Limit: n.limit, MaxFail: allow, FailFast: in.strict && n.failFast})
			} else {
				f, err = tk.Serial(ctx, n.site, set, body, SerialPolicy{Batch: []fleet.Size{{Count: 1 + n.limit}}, MaxFail: allow})
			}
			in.check(set, f)
			if err != nil {
				return err
			}
		case 3:
			fut, err := tk.Spawn(ctx, n.site, func(ctx context.Context, tk *Task) (any, error) {
				return nil, in.run(ctx, tk, h, n.children)
			})
			if err != nil {
				return err
			}
			out, err := tk.Join([]*Future{fut}, allow)
			if err != nil {
				return err
			}
			in.trace.Store(out[0].Task, out[0].State.String())
		}
	}
	return nil
}

func (in *interp) set(idx []int) fleet.HostSet {
	var hs []*fleet.Host
	for _, i := range idx {
		hs = append(hs, in.all[i])
	}
	return fleet.NewHostSet(hs...)
}

func (in *interp) check(set fleet.HostSet, f Fanout) {
	in.c.mu.Lock()
	defer in.c.mu.Unlock()
	in.c.fanouts++
	out := f.Outcomes()
	if len(out) != set.Len() {
		in.c.badOrd++
		return
	}
	for i, h := range set.Hosts() {
		if out[i].Host != h {
			in.c.badOrd++
		}
		in.trace.Store(out[i].Task, out[i].State.String())
	}
}

func runGenerated(t *testing.T, seed uint64, strict bool) (*recorder, *interp) {
	t.Helper()
	rec := &recorder{}
	in, _ := runOn(t, seed, strict, rec)
	return rec, in
}

// runOn runs the program of seed on a store.
func runOn(t *testing.T, seed uint64, strict bool, d durability.Durability) (*interp, error) {
	t.Helper()
	const nhosts, forks = 6, 3
	hs := hosts(t, nhosts)
	seq := 0
	prog := gen(rand.New(rand.NewPCG(seed, 1)), 3, nhosts, &seq)
	jr := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), seed)) //nolint:gosec // jitter only
	var jmu sync.Mutex
	in := &interp{
		all:    hs.Hosts(),
		c:      &checker{forks: forks, onHost: map[string]int{}},
		rate:   8,
		strict: strict,
		jitter: func() time.Duration {
			jmu.Lock()
			defer jmu.Unlock()
			return time.Duration(jr.IntN(300)) * time.Microsecond
		},
	}
	_, err := run(t, Options{Forks: forks, Durability: d}, func(ctx context.Context, tk *Task) (any, error) {
		return nil, in.run(ctx, tk, nil, prog)
	})
	c := in.c
	if c.worst > forks || c.clashes > 0 || c.badOrd > 0 {
		t.Fatalf("seed %d: peak ops %d (forks %d), host lock clashes %d, fan-outs out of order %d", seed, c.worst, forks, c.clashes, c.badOrd)
	}
	return in, err
}

func (in *interp) outcomes() []string {
	var trace []string
	in.trace.Range(func(k, v any) bool { trace = append(trace, k.(string)+"="+v.(string)); return true })
	slices.Sort(trace)
	return trace
}

func snapshot(rec *recorder, in *interp) string {
	tasks := slices.Clone(rec.tasks)
	steps := slices.Clone(rec.steps)
	slices.Sort(tasks)
	slices.Sort(steps)
	return fmt.Sprint(tasks, steps, in.outcomes())
}

// TestStressDeterministic runs generated programs twice under random timing:
// the limits hold, outcomes are in fleet order, and the task IDs, step
// keys and outcomes are identical between runs.
func TestStressDeterministic(t *testing.T) {
	seeds := 40
	if testing.Short() {
		seeds = 8
	}
	fanouts, steps, failed := 0, 0, 0
	for seed := range uint64(seeds) {
		rec, in := runGenerated(t, seed, false)
		a := snapshot(rec, in)
		b := snapshot(runGenerated(t, seed, false))
		if a != b {
			t.Fatalf("seed %d: runs differ\n%s\n%s", seed, a, b)
		}
		fanouts, steps = fanouts+in.c.fanouts, steps+len(rec.steps)
		in.trace.Range(func(_, v any) bool {
			if v == "failed" {
				failed++
			}
			return true
		})
	}
	// The generator must exercise what it claims to.
	if fanouts < seeds || steps < 10*seeds || failed == 0 {
		t.Fatalf("weak programs: %d fan-outs, %d steps, %d failures over %d seeds", fanouts, steps, failed, seeds)
	}
	t.Logf("%d fan-outs, %d steps, %d failed bodies over %d seeds", fanouts, steps, failed, seeds)
}

// TestStressFailFast runs generated programs with strict failure policies:
// whatever the timing, the limits hold and every run ends.
func TestStressFailFast(t *testing.T) {
	seeds := 40
	if testing.Short() {
		seeds = 8
	}
	for seed := range uint64(seeds) {
		runGenerated(t, seed, true)
	}
}

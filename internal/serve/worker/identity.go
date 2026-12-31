package worker

import (
	"os"
	"strconv"
	"sync"
	"syscall"

	"github.com/dihedron/sidera/internal/serve/store"
)

// voyage is the name of a run's voyage with that of its project: two projects
// may have a voyage of the same name.
func voyage(j *store.Job) string { return j.ProjectName + "/" + j.Voyage }

// selectors say to a SPIRE agent what a run is (.specs/sidera-identity.md §3).
// They come from the database only, never from the course.
func selectors(j *store.Job) []string {
	out := []string{
		"project:" + j.ProjectName,
		"voyage:" + voyage(j),
		"mode:" + j.Mode,
		"approved:" + strconv.FormatBool(j.Approved()),
		"trigger:" + j.Trigger,
	}
	for _, g := range j.Groups {
		out = append(out, "group:"+g)
	}
	return out
}

// Processes are the runs that a worker does now, by their process.
type Processes struct {
	mu   sync.Mutex
	runs map[int]process
}

type process struct {
	*os.Process
	selectors []string
}

// add notes the process of a run, which has not begun yet.
func (p *Processes) add(of *os.Process, j *store.Job) {
	if p == nil || j == nil { // no identities, or a course that is only read
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.runs == nil {
		p.runs = map[int]process{}
	}
	p.runs[of.Pid] = process{of, selectors(j)}
}

// remove forgets a process that has ended. Its ID may be that of another run
// by now.
func (p *Processes) remove(of *os.Process) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.runs[of.Pid].Process == of {
		delete(p.runs, of.Pid)
	}
}

// Of gives the selectors of the run that a process is; none for any other,
// also for a program that a run started. A run that has ended gives none, even
// before it is removed: the signal goes to the very process that was started,
// not to whatever has its ID now.
func (p *Processes) Of(pid int) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	r, ok := p.runs[pid]
	if !ok || r.Signal(syscall.Signal(0)) != nil {
		return nil
	}
	return r.selectors
}

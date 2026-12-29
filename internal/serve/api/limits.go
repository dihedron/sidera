package api

import (
	"net/http"
	"sync"
	"time"
)

// What a program may ask for at once, of one web process.
const (
	perSecond = 20
	following = 10 // requests that stay open to follow a run
)

var (
	errTooFast   = &refusal{http.StatusTooManyRequests, "too_many_requests", "More than 20 requests in a second."}
	errFollowing = &refusal{http.StatusTooManyRequests, "too_many_open", "The program follows 10 runs already."}
)

// meter counts what each program asks for. The zero value is ready.
type meter struct {
	mu     sync.Mutex
	second int64
	calls  map[int64]int // in this second
	open   map[int64]int
}

// call counts a request, and says whether it is one too many.
func (m *meter) call(program int64, now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := now.Unix(); s != m.second || m.calls == nil {
		m.second, m.calls = s, map[int64]int{}
	}
	m.calls[program]++
	return m.calls[program] <= perSecond
}

// follow counts a request that stays open until done is called; done is nil if
// there are too many.
func (m *meter) follow(program int64) (done func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.open[program] >= following {
		return nil
	}
	if m.open == nil {
		m.open = map[int64]int{}
	}
	m.open[program]++
	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.open[program]--; m.open[program] == 0 {
			delete(m.open, program)
		}
	}
}

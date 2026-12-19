package registry

import (
	"runtime/debug"
	"sync"
	"time"

	"github.com/katbyte/go-kt/clog"
)

// DefaultFreeMemoryAfter is how long a server is quiet before it hands back the memory it no longer needs.
const DefaultFreeMemoryAfter = 30 * time.Second

// quiet hands memory the process no longer needs back to the operating system once no tool has run for a while. After a large answer Go keeps what
// it used for minutes, so a server that answered one big call goes on holding it long after it went idle. It is handed back once for each quiet
// spell, and not again until another call has run. A nil quiet does nothing.
type quiet struct {
	after time.Duration
	// free is what hands the memory back; a test's own counts instead
	free func()

	mu      sync.Mutex
	running int
	timer   *time.Timer
}

// newQuiet is a quiet that waits this long: 0 is DefaultFreeMemoryAfter, and less than 0 is none at all.
func newQuiet(after time.Duration) *quiet {
	switch {
	case after < 0:
		return nil
	case after == 0:
		after = DefaultFreeMemoryAfter
	}

	return &quiet{after: after, free: debug.FreeOSMemory}
}

// started notes that a call is running, which ends the quiet.
func (q *quiet) started() {
	if q == nil {
		return
	}

	q.mu.Lock()
	defer q.mu.Unlock()

	q.running++
	if q.timer != nil {
		q.timer.Stop()
	}
}

// ended notes that a call is over, and starts the wait when it was the last one running.
func (q *quiet) ended() {
	if q == nil {
		return
	}

	q.mu.Lock()
	defer q.mu.Unlock()

	q.running--
	if q.running > 0 {
		return
	}

	if q.timer == nil {
		q.timer = time.AfterFunc(q.after, q.release)

		return
	}
	q.timer.Reset(q.after)
}

// release hands the memory back, unless a call started as the wait ran out.
func (q *quiet) release() {
	q.mu.Lock()
	idle := q.running == 0
	q.mu.Unlock()

	if !idle {
		return
	}

	q.free()
	clog.Log.Debugf("no tool has run for %s: memory no longer needed is handed back to the system", q.after)
}

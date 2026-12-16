package workbench

import (
	"sync"
	"time"
)

// eventBudget admits a limited number of events in each window of time: the
// reports a page may send, for one. The window starts with the first event
// after the previous one ended.
type eventBudget struct {
	mu      sync.Mutex
	started time.Time
	count   int
}

func (b *eventBudget) admit(limit int, window time.Duration, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if now.Sub(b.started) > window {
		b.started, b.count = now, 0
	}
	b.count++
	return b.count <= limit
}

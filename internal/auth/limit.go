package auth

import (
	"sync"
	"time"
)

const limitWindow = 10 * time.Minute

// limiter counts tries by key and forgets all of them every window, so it can't grow forever.
// In memory is enough, there is one api.
type limiter struct {
	mu    sync.Mutex
	since time.Time
	tries map[string]int
}

// take counts a try, and is false when there were already max of them
func (l *limiter) take(key string, max int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if time.Since(l.since) > limitWindow {
		l.since, l.tries = time.Now(), map[string]int{}
	}
	if l.tries[key] >= max {
		return false
	}
	l.tries[key]++
	return true
}

// giveBack takes a try back, a good login doesn't count
func (l *limiter) giveBack(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.tries[key] > 0 {
		l.tries[key]--
	}
}

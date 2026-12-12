package api

import (
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"
)

const ticketTTL = 30 * time.Second

// tickets authorize one WebSocket upgrade: browsers cannot set headers on it,
// and a short one-time value in the URL is harmless if it lands in a log.
type tickets struct {
	mu sync.Mutex
	m  map[string]ticket
}

type ticket struct {
	session string
	exp     time.Time
}

func newTickets() *tickets { return &tickets{m: map[string]ticket{}} }

func randHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func (t *tickets) issue(session string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	for k, v := range t.m { // unused tickets would pile up otherwise
		if now.After(v.exp) {
			delete(t.m, k)
		}
	}
	k := randHex(32)
	t.m[k] = ticket{session: session, exp: now.Add(ticketTTL)}
	return k
}

// take consumes the ticket and reports whether it was valid for session.
func (t *tickets) take(k, session string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	v, ok := t.m[k]
	delete(t.m, k)
	return ok && v.session == session && time.Now().Before(v.exp)
}

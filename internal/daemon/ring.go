package daemon

import (
	"slices"
	"sync"
)

const scrollback = 256 << 10

// ring keeps the last size bytes of output; writes never block.
type ring struct {
	mu     sync.Mutex
	size   int
	buf    []byte        // up to twice size, so not every write moves it
	n      int64         // bytes written; also the next offset
	notify chan struct{} // closed and replaced on every write
}

func newRing(size int) *ring { return &ring{size: size, notify: make(chan struct{})} }

func (r *ring) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.n += int64(len(p))
	r.buf = append(r.buf, p...)
	if len(r.buf) > 2*r.size {
		r.buf = slices.Clone(r.buf[len(r.buf)-r.size:]) // a copy: readers may hold the old one
	}
	close(r.notify)
	r.notify = make(chan struct{})
	return len(p), nil
}

// read returns bytes from off, the next offset and a
// channel closed by the next write; a late reader starts at the oldest byte.
func (r *ring) read(off int64) ([]byte, int64, <-chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	last := min(r.n-off, int64(len(r.buf)), int64(r.size))
	return r.buf[int64(len(r.buf))-last:], r.n, r.notify
}

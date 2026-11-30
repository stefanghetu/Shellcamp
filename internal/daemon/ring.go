package daemon

import "sync"

const scrollback = 256 << 10 //256kb is more than enough

// ring keeps the last len(buf) bytes of a shell's output. Writes never block.
type ring struct {
	mu     sync.Mutex
	buf    []byte
	n      int64         // bytes written since start, also the offset of the next byte
	notify chan struct{} // closed and replaced on every write
}

func newRing(size int) *ring {
	return &ring{buf: make([]byte, size), notify: make(chan struct{})}
}

func (r *ring) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	total := len(p)
	size := len(r.buf)
	if len(p) > size {
		r.n += int64(len(p) - size)
		p = p[len(p)-size:]
	}
	for len(p) > 0 {
		c := copy(r.buf[r.n%int64(size):], p)
		r.n += int64(c)
		p = p[c:]
	}
	close(r.notify)
	r.notify = make(chan struct{})
	return total, nil
}

// read returns the bytes from offset off on, the offset after them and a
// channel closed by the next write. A reader that fell behind skips to the
// oldest byte still held.
func (r *ring) read(off int64) ([]byte, int64, <-chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	size := int64(len(r.buf))
	off = max(off, r.n-size)
	out := make([]byte, 0, r.n-off)
	for off < r.n {
		i := off % size
		end := min(size, i+r.n-off)
		out = append(out, r.buf[i:end]...)
		off += end - i
	}
	return out, r.n, r.notify
}

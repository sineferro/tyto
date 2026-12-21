// SPDX-License-Identifier: BSD-3-Clause

package emulated

import "sync"

// ringSize is how much of the console's text is kept.
const ringSize = 64 << 10

// ring keeps the newest ringSize bytes written to it.
type ring struct {
	mu   sync.Mutex
	buf  []byte
	next int // where the next byte goes, once the buffer is full
}

func (r *ring) Write(b []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := len(b)
	if len(r.buf) < ringSize {
		room := min(len(b), ringSize-len(r.buf))
		r.buf = append(r.buf, b[:room]...)
		b = b[room:]
	}
	if len(b) >= ringSize {
		copy(r.buf, b[len(b)-ringSize:])
		r.next = 0
		return n, nil
	}
	for len(b) > 0 {
		c := copy(r.buf[r.next:], b)
		r.next = (r.next + c) % ringSize
		b = b[c:]
	}
	return n, nil
}

// text is a copy of what is kept, oldest first.
func (r *ring) text() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]byte, 0, len(r.buf))
	out = append(out, r.buf[r.next:]...)
	return append(out, r.buf[:r.next]...)
}

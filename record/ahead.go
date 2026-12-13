// SPDX-License-Identifier: BSD-3-Clause

package record

import (
	"errors"
	"io"
	"sync"
)

// aheadSize is how much of a connection is read ahead of its consumer.
const aheadSize = 64 << 10

var errAborted = errors.New("record: connection ended by the proxy")

// ahead reads a connection ahead of its consumer into a bounded buffer, so the connection's end is seen while
// the consumer is busy elsewhere. With the buffer full it stops reading, which holds the peer back as a
// direct connection would.
type ahead struct {
	src   io.Reader
	ended func() // called once src has failed or ended

	mu      sync.Mutex
	buf     []byte // what is read and not yet taken is buf[off:]
	off     int
	err     error
	aborted bool
	changed chan struct{} // closed and replaced at each change
}

func newAhead(src io.Reader, ended func()) *ahead {
	a := &ahead{src: src, ended: ended, buf: make([]byte, 0, aheadSize), changed: make(chan struct{})}
	go a.fill()
	return a
}

func (a *ahead) notify() {
	close(a.changed)
	a.changed = make(chan struct{})
}

func (a *ahead) fill() {
	// A TLS read returns at most a record, 16 KiB.
	tmp := make([]byte, 16<<10)
	for {
		a.mu.Lock()
		room := aheadSize - (len(a.buf) - a.off)
		if room == 0 {
			changed := a.changed
			a.mu.Unlock()
			<-changed
			continue
		}
		a.mu.Unlock()
		n, err := a.src.Read(tmp[:min(room, len(tmp))])
		a.mu.Lock()
		if !a.aborted {
			if cap(a.buf)-len(a.buf) < n {
				a.buf, a.off = append(a.buf[:0], a.buf[a.off:]...), 0
			}
			a.buf = append(a.buf, tmp[:n]...)
			a.err = err
			a.notify()
		}
		a.mu.Unlock()
		if err != nil {
			a.ended()
			return
		}
	}
}

func (a *ahead) Read(p []byte) (int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for {
		switch {
		case a.aborted:
			return 0, errAborted
		case a.off < len(a.buf):
			n := copy(p, a.buf[a.off:])
			a.off += n
			a.notify()
			return n, nil
		case a.err != nil:
			return 0, a.err
		}
		changed := a.changed
		a.mu.Unlock()
		<-changed
		a.mu.Lock()
	}
}

// poll says whether a read would return at once, and gives a channel closed at the next change.
func (a *ahead) poll() (bool, <-chan struct{}) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.aborted || a.off < len(a.buf) || a.err != nil, a.changed
}

// full says whether the buffer is full, so the connection's end would not be seen, and gives a channel closed at
// the next change.
func (a *ahead) full() (bool, <-chan struct{}) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return !a.aborted && a.err == nil && len(a.buf)-a.off == aheadSize, a.changed
}

// abort drops what is buffered and fails every read from now on.
func (a *ahead) abort() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.aborted {
		a.aborted, a.buf, a.off = true, nil, 0
		a.notify()
	}
}

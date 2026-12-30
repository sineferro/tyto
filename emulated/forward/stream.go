// SPDX-License-Identifier: BSD-3-Clause

// Package forward carries a node's connections to the firmware of its emulated controller and back, byte for byte: it reads
// no request and rewrites no answer, and holds nothing up beyond the bounds it keeps. What a fault does to a connection
// or a datagram is the caller's, which decides before it hands one on. It lives beside the controller because the controller
// is what it forwards to, and knows no fault, no node and no protocol.
package forward

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"github.com/sineferro/libhootl/clock"
)

// Dial opens the connection to the firmware.
type Dial func(ctx context.Context) (net.Conn, error)

// Table is the connections of clients that a relay holds, in the cap it was given: those held by a fault, and those spliced.
type Table struct {
	max int

	mu     sync.Mutex
	conns  map[net.Conn]struct{}
	closed bool
	wg     sync.WaitGroup
}

// NewTable is a table of at most max connections.
func NewTable(max int) *Table { return &Table{max: max, conns: map[net.Conn]struct{}{}} }

// Add holds c, and gives what ends the hold once c is done with; it does not close c. It refuses where the table is full or
// closed, and the caller then resets c.
func (t *Table) Add(c net.Conn) (done func(), ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed || len(t.conns) >= t.max {
		return nil, false
	}
	t.conns[c] = struct{}{}
	t.wg.Add(1)
	return sync.OnceFunc(func() {
		t.mu.Lock()
		delete(t.conns, c)
		t.mu.Unlock()
		t.wg.Done()
	}), true
}

// Reset resets every connection held, as the death of the firmware's process resets what it held. A connection that comes
// after is held as before.
func (t *Table) Reset() {
	t.mu.Lock()
	held := make([]net.Conn, 0, len(t.conns))
	for c := range t.conns {
		held = append(held, c)
	}
	t.mu.Unlock()
	for _, c := range held {
		Abort(c)
	}
}

// Close resets what is held, takes no more and waits for every connection to be done with.
func (t *Table) Close() {
	t.mu.Lock()
	t.closed = true
	t.mu.Unlock()
	t.Reset()
	t.wg.Wait()
}

// Len is how many connections are held.
func (t *Table) Len() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.conns)
}

// Abort closes c so that its peer is sent a reset where the connection is TCP.
func Abort(c net.Conn) {
	if tc, ok := c.(*net.TCPConn); ok {
		_ = tc.SetLinger(0)
	}
	_ = c.Close()
}

// Splice carries bytes between client and a connection to the firmware, each way untouched and as they come, until both ways
// have ended. A way that ends cleanly shuts its end of the other, and the other may go on for halfOpen on clk, after which
// both are closed; a way that fails resets both, as a peer that reset would, and so does a side that does not take
// what it is sent for halfOpen; one that is only quiet stays. Both are closed where ctx ends, and a firmware that cannot be
// reached resets the client. It closes client.
func Splice(ctx context.Context, clk clock.Clock, client net.Conn, dial Dial, halfOpen time.Duration) {
	up, err := dial(ctx)
	if err != nil {
		Abort(client)
		return
	}
	defer client.Close()
	defer up.Close()
	var (
		mu    sync.Mutex
		ended int
		timer clock.Timer
	)
	reset := func() { Abort(client); Abort(up) }
	defer context.AfterFunc(ctx, reset)()
	pump := func(dst net.Conn, carry func() error, wg *sync.WaitGroup) {
		defer wg.Done()
		if err := carry(); err != nil {
			reset()
			return
		}
		shut(dst)
		mu.Lock()
		defer mu.Unlock()
		if ended++; ended == 1 {
			timer = clk.AfterFunc(halfOpen, reset)
		}
	}
	var wg sync.WaitGroup
	wg.Add(2)
	if c, ok := client.(interface{ SetWriteBuffer(bytes int) error }); ok {
		// A write waits until a part of what is buffered has gone. The system would buffer megabytes, and a client that is slow
		// but reads would be taken for one that does not.
		_ = c.SetWriteBuffer(clientBuffer)
	}
	go pump(up, func() error { return towards(clk, up, client, halfOpen, reset) }, &wg)
	go pump(client, func() error { return towards(clk, client, up, halfOpen, reset) }, &wg)
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	if timer != nil {
		timer.Stop()
	}
}

// clientBuffer is the bytes the system is asked to hold of what a client has not read yet.
const clientBuffer = 64 << 10

// towards is io.Copy from src to dst, which calls stalled once one write takes longer than bound. A firmware whose machine
// stopped would else hold the way open after the client has gone, and a client that never reads hold its place for good.
func towards(clk clock.Clock, dst io.Writer, src io.Reader, bound time.Duration, stalled func()) error {
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			t := clk.AfterFunc(bound, stalled)
			_, werr := dst.Write(buf[:n])
			t.Stop()
			if werr != nil {
				return werr
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// shut ends the writing of c, so that its peer reads the end, or closes it where that cannot be told apart.
func shut(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
		return
	}
	_ = c.Close()
}

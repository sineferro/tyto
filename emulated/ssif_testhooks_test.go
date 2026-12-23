// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package emulated

import (
	"bytes"
	"context"
	"errors"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/tyto/emulated/ssif"
	"github.com/sineferro/tyto/platform"
)

const ssifAddr = 0x10

// ssifBMC is the firmware's side of the bus, as the emulator's socket gives it: it answers each of the host's bytes by the rules
// of SMBus blocks, puts the writes of a request together and gives the answer in the blocks it is read in. The knobs say how it
// goes wrong; each is set before the request it is for.
type ssifBMC struct {
	t  *testing.T
	ln *net.UnixListener

	mu       sync.Mutex
	conn     net.Conn
	reqs     [][]byte // the requests it took whole
	handle   func(req []byte) []byte
	refuse   map[string]int // how many times it refuses each kind of byte ("W", "wcmd", "wlen", "wdata", "R") before it takes one
	noRead   bool           // it refuses every read: it is on the register set that takes none
	emptyFor int            // how many reads of the answer's first block come back empty
	overlong bool           // the answer's first block has a length byte past the most a block holds
	silentAt int            // the host's n-th byte of the connection that no answer comes to; 0 for none
	dropAt   int            // the host's n-th byte of the connection after which the connection is closed; 0 for none
	dead     bool           // no request ever gets an answer
	silent   chan struct{}  // gets a value as a byte is left unanswered
	conns    int
	opens    int // the bytes of the connection it is on
	hostGone chan struct{}

	wr     []byte // what the transfer in hand has written
	inW    bool
	asm    []byte // the blocks of a request so far
	answer []byte
	rd     []byte // what the read in hand gives
	rdSent int
	more   int // the number of the next block of the answer's second kind
}

func playSSIF(t *testing.T, r *rig, handle func([]byte) []byte) *ssifBMC {
	t.Helper()
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(r.dir, ssifSocket), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	b := &ssifBMC{t: t, ln: ln, handle: handle, refuse: map[string]int{}, silent: make(chan struct{}, 8),
		hostGone: make(chan struct{}, 8)}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			b.mu.Lock()
			b.conn, b.conns, b.opens, b.wr, b.inW, b.rd = conn, b.conns+1, 0, nil, false, nil
			b.mu.Unlock()
			b.serve(conn)
			conn.Close()
		}
	}()
	return b
}

func (b *ssifBMC) serve(conn net.Conn) {
	for {
		var in [2]byte
		if _, err := readFull(conn, in[:]); err != nil {
			b.hostGone <- struct{}{}
			return
		}
		if !b.step(conn, in[0], in[1]) {
			return
		}
	}
}

func readFull(c net.Conn, p []byte) (int, error) {
	n := 0
	for n < len(p) {
		m, err := c.Read(p[n:])
		n += m
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

func (b *ssifBMC) refused(kind string) bool {
	if b.refuse[kind] > 0 {
		b.refuse[kind]--
		return true
	}
	return false
}

// step takes one byte of the host's, and says whether the connection goes on.
func (b *ssifBMC) step(conn net.Conn, op, v byte) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.opens++
	if b.opens == b.silentAt {
		b.silentAt = 0
		b.silent <- struct{}{}
		return true
	}
	if b.opens == b.dropAt {
		b.dropAt = 0
		return false
	}
	reply := func(refused bool) {
		out := byte(0)
		if refused {
			out = 1
		}
		_, _ = conn.Write([]byte{out})
	}
	switch op {
	case 'W':
		refused := v != ssifAddr<<1 && v != ssifAddr || b.refused("W")
		b.wr, b.inW, b.rd = nil, !refused, nil
		reply(refused)
	case 'w':
		refused := !b.inW
		switch n := len(b.wr); {
		case n == 0 && b.refused("wcmd"), n == 1 && b.refused("wlen"), n > 1 && b.refused("wdata"):
			refused = true
		}
		if !refused {
			b.wr = append(b.wr, v)
		}
		reply(refused)
	case 'R':
		refused := b.noRead || len(b.wr) != 1 || b.refused("R")
		if !refused {
			b.rd, b.rdSent = b.block(b.wr[0]), 0
		}
		reply(refused)
	case 'r':
		out := byte(0xff)
		if b.rdSent < len(b.rd) {
			out = b.rd[b.rdSent]
			b.rdSent++
		}
		_, _ = conn.Write([]byte{out})
	case 'p':
		b.finish()
	}
	return true
}

// finish ends the transfer in hand: a write of a whole block is taken, a request that it completes is answered.
func (b *ssifBMC) finish() {
	w := b.wr
	b.wr, b.inW = nil, false
	if len(w) < 2 || int(w[1]) != len(w)-2 {
		return
	}
	switch cmd, data := w[0], w[2:]; cmd {
	case 2:
		b.asm = nil
		b.take(data)
	case 6:
		b.asm = append([]byte(nil), data...)
	case 7:
		b.asm = append(b.asm, data...)
	case 8:
		b.take(append(b.asm, data...))
		b.asm = nil
	}
}

func (b *ssifBMC) take(req []byte) {
	b.reqs = append(b.reqs, append([]byte(nil), req...))
	if !b.dead {
		b.answer = b.handle(req)
		b.more = 0
	}
}

// block is the block that a read of cmd gives, with its length byte first.
func (b *ssifBMC) block(cmd byte) []byte {
	if cmd == 3 {
		b.more = 0
		switch {
		case b.overlong && b.answer != nil:
			b.overlong = false
			return append([]byte{ssif.Block + 1}, make([]byte, ssif.Block+1)...)
		case b.answer == nil || b.emptyFor > 0:
			b.emptyFor = max(b.emptyFor-1, 0)
			return []byte{0}
		case len(b.answer) <= 32:
			out := append([]byte{byte(len(b.answer))}, b.answer...)
			b.answer = nil
			return out
		}
		first := append([]byte{32, 0, 1}, b.answer[:30]...)
		b.answer = b.answer[30:]
		return first
	}
	if len(b.answer) > 31 {
		out := append([]byte{32, byte(b.more)}, b.answer[:31]...)
		b.answer, b.more = b.answer[31:], b.more+1
		return out
	}
	out := append([]byte{byte(len(b.answer) + 1), 0xff}, b.answer...)
	b.answer = nil
	return out
}

func (b *ssifBMC) requests() [][]byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([][]byte(nil), b.reqs...)
}

func (b *ssifBMC) set(f func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	f()
}

// echoed answers a request whose first data byte is the length of the answer's data, as that many bytes of a pattern.
func echoed(req []byte) []byte {
	n := 0
	if len(req) > 2 {
		n = int(req[2])
	}
	out := []byte{(req[0]>>2 + 1) << 2, req[1], 0}
	for i := range n {
		out = append(out, byte(i%250)+1)
	}
	return out
}

func withSSIF() *platform.Recipe {
	rec := recipe(time.Hour)
	rec.SSIF = &platform.RecipeSSIF{Bus: "aspeed.i2c.bus.11", Address: ssifAddr}
	return rec
}

// askSSIF sends the request in the background and advances the clock where the host waits on it: past a pause, and past the
// wait for a byte that no one answers.
func (r *rig) askSSIF(c *Controller, rq Request, bmc *ssifBMC) asked {
	r.t.Helper()
	return r.overSSIF(bmc, func() (Reply, error) { return c.Ask(context.Background(), rq) })
}

// overSSIF runs ask in the background and drives the clock as askSSIF does.
func (r *rig) overSSIF(bmc *ssifBMC, ask func() (Reply, error)) asked {
	r.t.Helper()
	done, out := make(chan struct{}), make(chan asked, 1)
	go func() {
		reply, err := ask()
		out <- asked{reply, err}
		close(done)
	}()
	handled, polled := 0, map[time.Duration]int{}
next:
	for {
		n, sig := r.clk.Seen(ssifPause)
		if n > handled {
			handled = n
			r.clk.Advance(ssifPause)
			continue
		}
		for _, wait := range pollWaits {
			if n, _ := r.clk.Seen(wait); n > polled[wait] {
				polled[wait] = n
				r.clk.Advance(wait)
				continue next
			}
		}
		select {
		case <-done:
			return <-out
		case <-sig:
		case <-bmc.silent:
			r.clk.Advance(ssifOp)
		case <-time.After(failsafe):
			r.t.Fatal("the request never ended")
		}
	}
}

// pollWaits are the waits between the reads of an answer that the firmware has not made: short at first, then steady.
var pollWaits = []time.Duration{10 * time.Millisecond, 20 * time.Millisecond, 40 * time.Millisecond, 80 * time.Millisecond,
	160 * time.Millisecond, 250 * time.Millisecond}

func requestOf(data int) Request {
	d := make([]byte, data)
	for i := range d {
		d[i] = byte(i%200) + 3
	}
	return Request{NetFn: 6, Cmd: 0x51, Data: d}
}

func bodyOf(rq Request) []byte { return append([]byte{rq.NetFn << 2, rq.Cmd}, rq.Data...) }

func TestSSIF(t *testing.T) {
	boot := func(t *testing.T) (*rig, *Controller, *ssifBMC) {
		r := newRig(t)
		c := r.open(withSSIF())
		r.running(c)
		return r, c, playSSIF(t, r, echoed)
	}
	// warm is a request answered, after which the host's link is made and has probed.
	warm := func(t *testing.T, r *rig, c *Controller, bmc *ssifBMC) {
		t.Helper()
		if got := r.askSSIF(c, getDeviceID, bmc); got.err != nil {
			t.Fatalf("the first request: %+v", got)
		}
	}
	t.Run("T-EMUC-054", func(t *testing.T) {
		r, c, bmc := boot(t)
		bmc.set(func() { bmc.noRead = true })
		for i := range 2 {
			got := r.askSSIF(c, getDeviceID, bmc)
			if !errors.Is(got.err, ErrNoSSIF) || got.reply.Code != CodeUnavailable {
				t.Fatalf("request %d: %+v", i, got)
			}
		}
		if n := len(bmc.requests()); n != 0 {
			t.Errorf("%d requests reached a firmware that takes no read", n)
		}
		if n := strings.Count(r.log.String(), "refuses IPMI over SMBus"); n != 1 {
			t.Errorf("the refusal is logged %d times, not once: %q", n, r.log.String())
		}
		bmc.set(func() { bmc.noRead = false })
	})
	t.Run("a firmware that took no read is asked again once it has been reset", func(t *testing.T) {
		r := newRig(t)
		cfg := r.config(withSSIF())
		reset := make(chan struct{}, 8)
		cfg.onReset = func() { reset <- struct{}{} }
		c := r.openWith(cfg)
		f := r.running(c)
		bmc := playSSIF(t, r, echoed)
		bmc.set(func() { bmc.noRead = true })
		for i := range 2 {
			if got := r.askSSIF(c, getDeviceID, bmc); !errors.Is(got.err, ErrNoSSIF) {
				t.Fatalf("a request of firmware %d that takes no read: %+v", i, got)
			}
			f.FirmwareReset()
			await(t, reset, "the reset")
		}
		bmc.set(func() { bmc.noRead = false })
		if got := r.askSSIF(c, getDeviceID, bmc); got.err != nil {
			t.Errorf("a request of the firmware that takes reads: %+v", got)
		}
	})
	t.Run("T-EMUC-056", func(t *testing.T) {
		t.Run("sizes", func(t *testing.T) {
			r, c, bmc := boot(t)
			// The data of a request counts 2 less than its message; its first byte gives the answer's data length.
			for _, size := range []struct{ data, answer int }{{0, 0}, {1, 29}, {30, 30}, {31, 61}, {62, 62}, {63, 92}, {253, 252},
				{30, 0}, {253, 0}, {1, 90}} {
				rq := requestOf(size.data)
				if size.data > 0 {
					rq.Data[0] = byte(size.answer)
				}
				before := len(bmc.requests())
				got := r.askSSIF(c, rq, bmc)
				want := echoed(bodyOf(rq))
				if got.err != nil || got.reply.Code != 0 || !bytes.Equal(got.reply.Data, want[3:]) {
					t.Fatalf("request of %d, answer of %d: %+v", size.data+2, size.answer+3, got)
				}
				if reqs := bmc.requests(); len(reqs) != before+1 || !bytes.Equal(reqs[before], bodyOf(rq)) {
					t.Fatalf("request of %d bytes reached the firmware as %v", size.data+2, reqs[before:])
				}
			}
			if n := r.clk.Armed(ssifPause); n != 0 {
				t.Errorf("a request that was answered waited %d times", n)
			}
		})
		t.Run("refusals are retried at once", func(t *testing.T) {
			for _, data := range []int{0, 62} {
				r, c, bmc := boot(t)
				bmc.set(func() { bmc.refuse = map[string]int{"W": 3, "wcmd": 2, "wlen": 2, "wdata": 2, "R": 2} })
				rq := requestOf(data)
				if data > 0 {
					rq.Data[0] = 70
				}
				got := r.askSSIF(c, rq, bmc)
				want := echoed(bodyOf(rq))
				if got.err != nil || !bytes.Equal(got.reply.Data, want[3:]) {
					t.Fatalf("a request of %d data bytes through refusals: %+v", data, got)
				}
				if reqs := bmc.requests(); len(reqs) != 1 || !bytes.Equal(reqs[0], bodyOf(rq)) {
					t.Errorf("the firmware took %d requests, which are not the one sent once", len(reqs))
				}
				if n := r.clk.Armed(ssifPause); n != 0 {
					t.Errorf("refusals made the host wait %d times, not retry at once", n)
				}
			}
		})
	})
	t.Run("T-EMUC-057", func(t *testing.T) {
		okAfter := func(t *testing.T, r *rig, c *Controller, bmc *ssifBMC) {
			t.Helper()
			bmc.set(func() { bmc.silentAt, bmc.dropAt, bmc.emptyFor, bmc.dead = 0, 0, 0, false })
			rq := requestOf(3)
			rq.Data[0] = 5
			if got := r.askSSIF(c, rq, bmc); got.err != nil || len(got.reply.Data) != 5 {
				t.Errorf("the request after it: %+v", got)
			}
		}
		t.Run("an empty answer", func(t *testing.T) {
			r, c, bmc := boot(t)
			warm(t, r, c, bmc)
			bmc.set(func() { bmc.emptyFor = 1 })
			rq := requestOf(2)
			rq.Data[0] = 4
			got := r.askSSIF(c, rq, bmc)
			if got.err != nil || len(got.reply.Data) != 4 {
				t.Fatalf("a request answered after an empty read: %+v", got)
			}
			if reqs := bmc.requests(); len(reqs) != 3 || !bytes.Equal(reqs[1], reqs[2]) { // after the first
				t.Errorf("the request was sent %d times, not twice", len(reqs)-1)
			}
			if n := r.clk.Armed(ssifPause); n != 1 {
				t.Errorf("the host waited %d times before it sent again, not once", n)
			}
		})
		t.Run("no answer to a byte", func(t *testing.T) {
			r, c, bmc := boot(t)
			warm(t, r, c, bmc)
			bmc.set(func() { bmc.silentAt = bmc.opens + 3 }) // the length byte of the next request
			rq := requestOf(2)
			rq.Data[0] = 4
			got := r.askSSIF(c, rq, bmc)
			if got.err != nil || len(got.reply.Data) != 4 {
				t.Fatalf("a request after a byte no one answered: %+v", got)
			}
			if bmc.conns != 2 {
				t.Errorf("the host used %d connections, not 2", bmc.conns)
			}
			if n := r.clk.Armed(ssifPause); n != 1 {
				t.Errorf("the host waited %d times before it sent again, not once", n)
			}
		})
		for _, kind := range []string{"W", "wcmd", "R"} {
			t.Run("an answer that takes long, the firmware refusing "+kind, func(t *testing.T) {
				r, c, bmc := boot(t)
				warm(t, r, c, bmc)
				bmc.set(func() {
					bmc.handle = func(req []byte) []byte {
						bmc.refuse[kind] = 10 // from the request's end on, as its software works
						return echoed(req)
					}
				})
				rq := requestOf(2)
				rq.Data[0] = 4
				got := r.askSSIF(c, rq, bmc)
				if got.err != nil || len(got.reply.Data) != 4 {
					t.Fatalf("a request answered after refusals: %+v", got)
				}
				if n := len(bmc.requests()); n != 2 { // the first
					t.Errorf("the request was sent %d times, not once", n-1)
				}
				if n := r.clk.Armed(ssifPause); n != 0 {
					t.Errorf("the host waited %d times to send again, not none", n)
				}
				// Each refusal costs the firmware's kernel a line of its log, so none follows another at once.
				for i, want := range []int{1, 1, 1, 1, 1, 5} {
					if n := r.clk.Armed(pollWaits[i]); n != want {
						t.Errorf("the host waited %v before it read again %d times, not %d", pollWaits[i], n, want)
					}
				}
			})
		}
		t.Run("an answer that never comes ends at the polls' limit", func(t *testing.T) {
			r, c, bmc := boot(t)
			warm(t, r, c, bmc)
			bmc.set(func() { bmc.refuse["R"] = 80 }) // well within the message's bound
			got := r.askSSIF(c, requestOf(2), bmc)
			if !errors.Is(got.err, ErrStalled) || got.reply.Code != CodeTimeout {
				t.Fatalf("a request whose answer the firmware kept refusing: %+v", got)
			}
			if n := r.clk.Armed(250 * time.Millisecond); n != 74 {
				t.Errorf("the host polled %d times at the steady wait, not 74 after the first and five sooner", n)
			}
			bmc.set(func() { bmc.refuse["R"] = 0 })
			okAfter(t, r, c, bmc)
		})
		t.Run("an answer of another request is sent again for", func(t *testing.T) {
			r, c, bmc := boot(t)
			warm(t, r, c, bmc)
			stale := true
			bmc.set(func() {
				bmc.handle = func(req []byte) []byte {
					out := echoed(req)
					if stale {
						stale, out[1] = false, out[1]+1
					}
					return out
				}
			})
			rq := requestOf(2)
			rq.Data[0] = 4
			if got := r.askSSIF(c, rq, bmc); got.err != nil || len(got.reply.Data) != 4 {
				t.Fatalf("a request first answered with another's answer: %+v", got)
			}
			if reqs := bmc.requests(); len(reqs) != 3 || !bytes.Equal(reqs[1], reqs[2]) { // after the first
				t.Errorf("the request was sent %d times, not twice", len(reqs)-1)
			}
		})
		t.Run("a block longer than a block has", func(t *testing.T) {
			r, c, bmc := boot(t)
			warm(t, r, c, bmc)
			bmc.set(func() { bmc.overlong = true })
			got := r.askSSIF(c, requestOf(2), bmc)
			if !errors.Is(got.err, ErrBadAnswer) || got.reply.Code != CodeFailed {
				t.Fatalf("a request answered with an overlong block: %+v", got)
			}
			if n := len(bmc.requests()); n != 2 { // and the first
				t.Errorf("the request was sent %d times, not once", n-1)
			}
			bmc.set(func() {
				if bmc.rdSent != 1 {
					t.Errorf("the host read %d bytes of the block, not its length alone", bmc.rdSent)
				}
			})
			okAfter(t, r, c, bmc)
		})
		t.Run("the connection lost midway", func(t *testing.T) {
			r, c, bmc := boot(t)
			warm(t, r, c, bmc)
			bmc.set(func() { bmc.dropAt = bmc.opens + 4 }) // after a byte of the next request's data
			rq := requestOf(2)
			rq.Data[0] = 4
			got := r.askSSIF(c, rq, bmc)
			if got.err != nil || len(got.reply.Data) != 4 {
				t.Fatalf("a request after the connection was lost: %+v", got)
			}
			if bmc.conns != 2 {
				t.Errorf("the host used %d connections, not 2", bmc.conns)
			}
			if n := r.clk.Armed(ssifPause); n != 1 {
				t.Errorf("the host waited %d times before it sent again, not once", n)
			}
		})
		t.Run("the limit", func(t *testing.T) {
			r, c, bmc := boot(t)
			warm(t, r, c, bmc)
			bmc.set(func() { bmc.dead = true })
			got := r.askSSIF(c, requestOf(2), bmc)
			if !errors.Is(got.err, ErrStalled) || got.reply.Code != CodeTimeout {
				t.Fatalf("a request no one answered: %+v", got)
			}
			if n := len(bmc.requests()); n != ssifTries+1 { // and the first
				t.Errorf("the request was sent %d times, not %d", n, ssifTries)
			}
			select {
			case <-bmc.hostGone:
			case <-time.After(failsafe):
				t.Error("the connection was not closed at the limit")
			}
			okAfter(t, r, c, bmc)
		})
	})
}

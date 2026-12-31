// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package emulated

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/libhootl/testing/await"
	"github.com/sineferro/roost/platform"
)

const (
	ssifAddr  = 0x10
	ssifBlock = 32 // the most bytes of a block
)

// ssifPause is the host's timer before it sends again, by which a test knows that it waits for that.
const ssifPause = 3 * time.Second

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
	refuse   map[string]int // how many times it refuses a start to write, "W", or to read, "R", before it takes one
	noRead   bool           // it refuses every read: it is on the register set that takes none
	overlong bool           // the answer's first block has a length byte past the most a block holds
	dropAt   int            // the host's n-th byte of the connection after which the connection is closed; 0 for none
	dead     bool           // no request ever gets an answer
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
	b := &ssifBMC{t: t, ln: ln, handle: handle, refuse: map[string]int{},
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
			return append([]byte{ssifBlock + 1}, make([]byte, ssifBlock+1)...)
		case b.answer == nil:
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

// askSSIF sends the request in the background and advances the clock where the host waits on it.
func (r *rig) askSSIF(c *Controller, rq ipmi.Request, bmc *ssifBMC) asked {
	r.t.Helper()
	return r.overSSIF(bmc, func() (ipmi.Answer, error) { return c.Ask(context.Background(), rq, false) })
}

// overSSIF runs ask in the background and drives the clock as askSSIF does.
func (r *rig) overSSIF(bmc *ssifBMC, ask func() (ipmi.Answer, error)) asked {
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
		case <-time.After(failsafe):
			r.t.Fatal("the request never ended")
		}
	}
}

// pollWaits are the waits between the reads of an answer that the firmware has not made: short at first, then steady.
var pollWaits = []time.Duration{10 * time.Millisecond, 20 * time.Millisecond, 40 * time.Millisecond, 80 * time.Millisecond,
	160 * time.Millisecond, 250 * time.Millisecond}

func requestOf(data int) ipmi.Request {
	d := make([]byte, data)
	for i := range d {
		d[i] = byte(i%200) + 3
	}
	return ipmi.Request{NetFn: 6, Command: 0x51, Data: d}
}

func bodyOf(rq ipmi.Request) []byte { return append([]byte{rq.NetFn << 2, rq.Command}, rq.Data...) }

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
			if !errors.Is(got.err, ErrNoSSIF) || got.reply.Completion != CodeUnavailable {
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
			await.Within(t, reset, "the reset")
		}
		if n := strings.Count(r.log.String(), "refuses IPMI over SMBus"); n != 2 {
			t.Errorf("the refusals of two firmwares are logged %d times: %q", n, r.log.String())
		}
		bmc.set(func() { bmc.noRead = false })
		if got := r.askSSIF(c, getDeviceID, bmc); got.err != nil {
			t.Errorf("a request of the firmware that takes reads: %+v", got)
		}
	})
	t.Run("a restart of the firmware ends the request", func(t *testing.T) {
		r := newRig(t)
		cfg := r.config(withSSIF())
		reset := make(chan struct{}, 8)
		cfg.onReset = func() { reset <- struct{}{} }
		c := r.openWith(cfg)
		f := r.running(c)
		bmc := playSSIF(t, r, func([]byte) []byte {
			f.FirmwareReset()
			<-reset // the monitor has told of it
			return nil
		})
		got := r.askSSIF(c, getDeviceID, bmc)
		if !errors.Is(got.err, ErrRestarted) || got.reply.Completion != CodeUnavailable {
			t.Errorf("the request the restart ended: %+v", got)
		}
		if n := len(bmc.requests()); n != 1 {
			t.Errorf("the firmware got the request %d times, want once", n)
		}
	})
	t.Run("the connection ends with the run", func(t *testing.T) {
		r, c, bmc := boot(t)
		warm(t, r, c, bmc)
		c.Close()
		await.Within(t, bmc.hostGone, "the end of the connection")
	})
	t.Run("T-EMUC-056", func(t *testing.T) {
		r, c, bmc := boot(t)
		// The data of a request counts 2 less than its message; its first byte gives the answer's data length.
		for _, size := range []struct{ data, answer int }{{0, 0}, {1, 90}, {253, 252}} {
			rq := requestOf(size.data)
			if size.data > 0 {
				rq.Data[0] = byte(size.answer)
			}
			before := len(bmc.requests())
			got := r.askSSIF(c, rq, bmc)
			want := echoed(bodyOf(rq))
			if got.err != nil || got.reply.Completion != 0 || !bytes.Equal(got.reply.Data, want[3:]) {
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
	t.Run("T-EMUC-057", func(t *testing.T) {
		okAfter := func(t *testing.T, r *rig, c *Controller, bmc *ssifBMC) {
			t.Helper()
			bmc.set(func() { bmc.dead = false })
			rq := requestOf(3)
			rq.Data[0] = 5
			if got := r.askSSIF(c, rq, bmc); got.err != nil || len(got.reply.Data) != 5 {
				t.Errorf("the request after it: %+v", got)
			}
		}
		t.Run("the connection lost midway", func(t *testing.T) {
			r, c, bmc := boot(t)
			warm(t, r, c, bmc)
			bmc.set(func() { bmc.dropAt = bmc.opens + 4 }) // after a byte of the next request's data
			rq := requestOf(2)
			rq.Data[0] = 4
			got := r.askSSIF(c, rq, bmc)
			if got.err != nil || len(got.reply.Data) != 4 {
				t.Fatalf("the request that met it: %+v", got)
			}
			if bmc.conns != 2 {
				t.Errorf("the host used %d connections, not 2", bmc.conns)
			}
		})
		t.Run("a block longer than a block has", func(t *testing.T) {
			r, c, bmc := boot(t)
			warm(t, r, c, bmc)
			bmc.set(func() { bmc.overlong = true })
			got := r.askSSIF(c, requestOf(2), bmc)
			if !errors.Is(got.err, ErrBadAnswer) || got.reply.Completion != CodeFailed {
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
		t.Run("the limit", func(t *testing.T) {
			r, c, bmc := boot(t)
			warm(t, r, c, bmc)
			bmc.set(func() { bmc.dead = true })
			got := r.askSSIF(c, requestOf(2), bmc)
			if !errors.Is(got.err, ErrStalled) || got.reply.Completion != CodeTimeout {
				t.Fatalf("a request no one answered: %+v", got)
			}
			await.Within(t, bmc.hostGone, "the end of the connection at the limit")
			okAfter(t, r, c, bmc)
		})
		t.Run("without an answer only a request that may be carried out twice is sent again", func(t *testing.T) {
			for once, times := range map[bool]int{false: 5, true: 1} {
				r, c, bmc := boot(t)
				warm(t, r, c, bmc)
				bmc.set(func() { bmc.dead = true })
				ask := func() (ipmi.Answer, error) { return c.Ask(context.Background(), requestOf(2), once) }
				if got := r.overSSIF(bmc, ask); !errors.Is(got.err, ErrStalled) {
					t.Errorf("once %t: %+v", once, got)
				}
				if n := len(bmc.requests()) - 1; n != times {
					t.Errorf("once %t: the firmware took it %d times, want %d", once, n, times)
				}
			}
		})
	})
}

// countedCtx counts the functions that wait for its end. Its Done is its own, or package context would look past it.
type countedCtx struct {
	context.Context
	done    chan struct{}
	waiting atomic.Int64
}

func (c *countedCtx) Done() <-chan struct{} { return c.done }

func (c *countedCtx) AfterFunc(func()) func() bool {
	c.waiting.Add(1)
	return sync.OnceValue(func() bool { c.waiting.Add(-1); return true })
}

// A connection that the host closed is not kept until the run ends: a firmware that answers nothing has the host dial again and
// again.
func TestSSIFLetsGoOfClosedConnections(t *testing.T) {
	r := newRig(t)
	if err := os.MkdirAll(r.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	playSSIF(t, r, echoed)
	c := &Controller{cfg: Config{Directory: r.dir, Recipe: &platform.Recipe{SSIF: &platform.RecipeSSIF{Address: ssifAddr}}}}
	ctx := &countedCtx{Context: t.Context(), done: make(chan struct{})}
	conn, err := c.newSSIFHost(&run{ctx: ctx}).Dial(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if n := ctx.waiting.Load(); n != 1 {
		t.Fatalf("the end of the run closes %d connections, want the open one", n)
	}
	conn.Close()
	if n := ctx.waiting.Load(); n != 0 {
		t.Errorf("the run holds %d closed connections, want none", n)
	}
}

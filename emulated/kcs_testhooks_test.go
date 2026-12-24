// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package emulated

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/platform"
)

// greets is a monitor's greeting, as a test sends it for a fake that gives none of its own.
const greets = `{"QMP": {"version": {"qemu": {"micro": 0, "minor": 0, "major": 9}, "package": ""}, "capabilities": []}}`

// The KCS states and codes a firmware's side plays.
const (
	bmcIdle  = 0
	bmcRead  = 1
	bmcWrite = 2
	bmcError = 3
)

// kcsBMC is the firmware's side of the KCS channel 3, played over the registers of the fake: it takes each byte the host
// writes and answers it as the interface's rules have the firmware do. handle is the firmware's software, which gives the
// answer to a request. A byte that stallAt names, counted from 1 over all the host writes, is taken by no one, once, until
// catchUp; one that strayAt names is taken into the error state, as by a firmware that lost its place.
type kcsBMC struct {
	f      *qemutest.Proc
	handle func(req []byte) []byte
	stall  chan struct{} // gets a value as the firmware holds back what it does next
	settle chan chan struct{}
	late   func() // what it held back, done at catchUp
	dead   bool   // the firmware does not catch up
	starts bool   // every start of a write is taken only at catchUp
	astray bool   // a write's start leaves the channel idle, not writing
	codes  []byte // the control codes the host wrote, in order
	// The next answer's first byte, or the next abort's status, is held back: the firmware takes the byte that asks for it
	// and moves to its read state, and gives the byte only at catchUp. An abort drops a byte held back.
	lateAnswer, lateStatus bool
	giving                 bool // a byte is held back
	early                  int  // the reads the host asked for while a byte was held back

	mu      sync.Mutex
	state   uint32
	buf     []byte
	ending  bool
	out     []byte
	sent    int
	writes  int
	stallAt int
	strayAt int
}

func (r *rig) playKCS(f *qemutest.Proc, handle func([]byte) []byte) *kcsBMC {
	b := &kcsBMC{f: f, handle: handle, stall: make(chan struct{}, 8), settle: make(chan chan struct{})}
	go func() {
		for {
			select {
			case w := <-f.LPC():
				b.react(w)
			case ack := <-b.settle:
				for len(f.LPC()) > 0 {
					b.react(<-f.LPC())
				}
				close(ack)
			case <-f.Gone:
				return
			}
		}
	}()
	r.kcs = b
	return b
}

// settled returns once the firmware has acted on every byte the host wrote so far, and the fake holds what it did. The clock
// moves on only after it: else the host's waits run out on a firmware that is only slow to be scheduled.
func (b *kcsBMC) settled() {
	b.f.Heard() // every byte written so far is queued for the firmware
	ack := make(chan struct{})
	select {
	case b.settle <- ack:
		<-ack
	case <-b.f.Gone:
		return
	}
	b.f.Heard()
}

func (r *rig) settled() {
	if r.kcs != nil {
		r.kcs.settled()
	}
}

// stallsAt has the firmware ignore the n-th byte the host writes, which the next request is the first of.
func (b *kcsBMC) stallsAt(n int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.stallAt = b.writes + n
}

// straysAt has the firmware take the n-th byte the host writes, which the next request is the first of, into its error state.
func (b *kcsBMC) straysAt(n int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.strayAt = b.writes + n
}

// restarted is the firmware's own state after a reset, which the fake's registers have as well.
func (b *kcsBMC) restarted() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.state, b.buf, b.ending, b.out, b.sent = bmcIdle, nil, false, nil, 0
}

func (b *kcsBMC) set(f func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	f()
}

// errored puts the channel in its error state, as a firmware that aborted on its own does, before the next request.
func (b *kcsBMC) errored() {
	b.set(func() { b.state = bmcError })
	b.f.LPCReply("3", false, bmcError<<kcsStateOf, nil)
	b.f.Sync()
}

// readsEarly is how many reads the host asked for while the firmware held its byte back.
func (b *kcsBMC) readsEarly() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.early
}

// written is the control codes the host wrote so far.
func (b *kcsBMC) written() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.codes)
}

// say takes the byte the host wrote and gives odr in the firmware's state.
func (b *kcsBMC) say(odr uint32) { b.f.LPCReply("3", true, b.state<<kcsStateOf, &odr) }

func (b *kcsBMC) react(w qemutest.LPCWrite) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.writes++
	if w.Command {
		b.codes = append(b.codes, w.Byte)
	}
	if b.writes == b.stallAt || b.starts && w.Command && w.Byte == kcsWriteStart {
		b.stallAt, b.late = 0, func() { b.apply(w) }
		b.stall <- struct{}{}
		return
	}
	if b.writes == b.strayAt {
		b.strayAt, b.state = 0, bmcError
		b.f.LPCReply("3", true, b.state<<kcsStateOf, nil)
		return
	}
	b.apply(w)
}

// catchUp has the firmware take the byte it had not, which it does after the host's wait for it ended.
func (b *kcsBMC) catchUp() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if late := b.late; late != nil && !b.dead {
		b.late = nil
		late()
	}
}

// give has the firmware, in its read state, give a byte: at once, or, where *held, only at catchUp.
func (b *kcsBMC) give(held *bool, odr uint32) {
	if !*held {
		b.say(odr)
		return
	}
	*held, b.giving = false, true
	b.f.LPCReply("3", true, b.state<<kcsStateOf, nil)
	b.late = func() {
		b.giving = false
		b.f.LPCReply("3", false, b.state<<kcsStateOf, &odr)
	}
	b.stall <- struct{}{}
}

func (b *kcsBMC) apply(w qemutest.LPCWrite) {
	if b.giving {
		if !w.Command && w.Byte == kcsRead {
			b.early++
		}
		b.giving, b.late = false, nil
	}
	switch {
	case w.Command && w.Byte == kcsGetStatusAbort:
		b.state, b.buf, b.ending, b.out, b.sent = bmcError, nil, false, nil, 0
		b.say(0)
	case w.Command && w.Byte == kcsWriteStart:
		b.state, b.buf, b.ending = bmcWrite, nil, false
		if b.astray {
			b.state = bmcIdle
		}
		b.say(0)
	case w.Command && w.Byte == kcsWriteEnd:
		b.ending = true
		b.say(0)
	case b.state == bmcError && !w.Command && w.Byte == 0:
		b.state = bmcRead
		b.give(&b.lateStatus, 0x01) // the status of an abort
	case b.state == bmcError && !w.Command && w.Byte == kcsRead:
		b.state = bmcIdle
		b.say(0)
	case b.state == bmcWrite && !w.Command && !b.ending:
		b.buf = append(b.buf, w.Byte)
		b.say(0)
	case b.state == bmcWrite && !w.Command && b.ending:
		b.buf = append(b.buf, w.Byte)
		b.out, b.sent, b.state = b.handle(b.buf), 0, bmcRead
		b.give(&b.lateAnswer, uint32(b.out[0]))
	case b.state == bmcRead && !w.Command && w.Byte == kcsRead:
		if b.sent++; b.sent < len(b.out) {
			b.say(uint32(b.out[b.sent]))
			return
		}
		b.state, b.out = bmcIdle, nil
		b.say(0)
	}
}

// answerTo is the firmware's software: of Get Device ID, the answer a firmware gives, and for anything else a completion
// code that tells the command was not understood.
func answerTo(req []byte) []byte {
	if len(req) >= 2 && req[0] == 6<<2 && req[1] == 1 {
		return []byte{7 << 2, 1, 0, 0x20, 0x01, 0x02, 0x03}
	}
	return []byte{(req[0]>>2 + 1) << 2, req[1], 0xc1}
}

var getDeviceID = Request{NetFn: 6, Cmd: 1}

// drive advances the controller's clock for what waits on it until done has a value: a poll by the step of a poll, and, once the
// firmware has stalled, by the whole of the wait for a step, so that the wait is the one that ends; the firmware then takes the
// byte it had not, unless it is dead.
func (r *rig) drive(done <-chan struct{}, bmc *kcsBMC) {
	r.t.Helper()
	r.held(done, bmc, kcsStep+time.Millisecond)
}

// held is drive with the firmware taking a byte it stalled on late after the host's wait for it began. A dead firmware's every
// wait is let run out, with a poll's step between two of them: a command of the monitor that the host had under way as one
// ended is answered before the next, and no command sees the clock pass its own timeout.
func (r *rig) held(done <-chan struct{}, bmc *kcsBMC, late time.Duration) {
	r.t.Helper()
	handled, after, stalled, rested := 0, 0, false, true
	var stall <-chan struct{}
	if bmc != nil {
		stall = bmc.stall
	}
	told := func() { stalled, after = true, r.clk.Armed(kcsPoll) }
	for {
		n, sig := r.clk.Seen(kcsPoll)
		if n > handled {
			// A poll armed since the stall was told is of a wait begun after the byte, which arms its bound before its poll. One
			// armed before may be of an earlier wait, which a long advance let poll on its own.
			handled = n
			r.settled()
			// A host that polls again before every look would keep a stall from being seen while the clock runs on.
			select {
			case <-stall:
				told()
			default:
			}
			switch {
			case stalled && n > after && bmc.dead && rested:
				r.clk.Advance(kcsStep + time.Millisecond)
				rested = false
			case stalled && n > after && !bmc.dead && late < kcsStep:
				// The wait's bound is not reached: the firmware gives its byte once the host has polled again.
				r.clk.Advance(late)
				r.polledAgain(done, n)
				bmc.catchUp()
				stalled = false
			case stalled && n > after && !bmc.dead:
				// The polls the advance wakes re-arm inside it, before the bound falls due, so a poll is no sign that the
				// host has seen the bound: a new wait is. A byte the firmware gives so late races the abort's writes.
				began := r.clk.Armed(kcsStep)
				r.clk.Advance(late)
				r.waitBegun(done, began)
				bmc.catchUp()
				stalled = false
			default:
				r.clk.Advance(kcsPoll)
				rested = true
			}
			continue
		}
		select {
		case <-done:
			return
		case <-stall:
			told()
		case <-sig:
		case <-time.After(failsafe):
			r.t.Fatal("the request never ended")
		}
	}
}

// waitBegun returns once the host has begun a wait for a step past the n-th, or its request is done.
func (r *rig) waitBegun(done <-chan struct{}, n int) {
	r.t.Helper()
	for {
		have, sig := r.clk.Seen(kcsStep)
		if have > n {
			return
		}
		select {
		case <-done:
			return
		case <-sig:
		case <-time.After(failsafe):
			r.t.Fatal("the host never began a new wait")
		}
	}
}

// polledAgain returns once the host has armed a poll past the n-th, or its request is done.
func (r *rig) polledAgain(done <-chan struct{}, n int) {
	r.t.Helper()
	for {
		have, sig := r.clk.Seen(kcsPoll)
		if have > n {
			return
		}
		select {
		case <-done:
			return
		case <-sig:
		case <-time.After(failsafe):
			r.t.Fatal("the host never polled again")
		}
	}
}

type asked struct {
	reply Reply
	err   error
}

// ask sends the request in the background, and drives the clock until it has an answer.
func (r *rig) ask(c *Controller, rq Request, bmc *kcsBMC) asked {
	r.t.Helper()
	done, out := make(chan struct{}), make(chan asked, 1)
	go func() {
		reply, err := c.Ask(context.Background(), rq)
		out <- asked{reply, err}
		close(done)
	}()
	r.drive(done, bmc)
	return <-out
}

func withKCS() *platform.Recipe {
	rec := recipe(time.Hour)
	rec.KCS = 3
	return rec
}

func TestKCS(t *testing.T) {
	deviceID := []byte{0x20, 0x01, 0x02, 0x03}
	t.Run("an answer", func(t *testing.T) {
		r := newRig(t)
		c := r.open(withKCS())
		f := r.running(c)
		r.playKCS(f, answerTo)
		for i := range 3 {
			got := r.ask(c, getDeviceID, nil)
			if got.err != nil || got.reply.Code != 0 || !bytes.Equal(got.reply.Data, deviceID) {
				t.Fatalf("request %d: %+v", i, got)
			}
		}
		got := r.ask(c, Request{NetFn: 6, Cmd: 0x7f, Data: []byte{1, 2, 3}}, nil)
		if got.err != nil || got.reply.Code != 0xc1 || len(got.reply.Data) != 0 {
			t.Errorf("a command the firmware does not know: %+v", got)
		}
	})
	t.Run("the firmware's own steps leave the host's command/data bit", func(t *testing.T) {
		r := newRig(t)
		c := r.open(withKCS())
		f := r.running(c)
		c.mu.Lock()
		h := &kcsHost{c: c, r: c.cur, chn: "3"}
		c.mu.Unlock()
		h.seen = h.r.client.Seen(resetName)
		if err := h.put("str", kcsCD); err != nil {
			t.Fatal(err)
		}
		// A byte the firmware gives late lands between the host's choice of the command register and its abort.
		odr := uint32(0x55)
		f.LPCReply("3", false, bmcRead<<kcsStateOf, &odr)
		f.Sync()
		if err := h.put("idr", kcsGetStatusAbort); err != nil {
			t.Fatal(err)
		}
		select {
		case w := <-f.LPC():
			if !w.Command || w.Byte != kcsGetStatusAbort {
				t.Errorf("the firmware took %+v, not the abort as a command", w)
			}
		case <-time.After(failsafe):
			t.Fatal("the firmware never saw the abort")
		}
		f.LPCReply("3", true, bmcError<<kcsStateOf, nil)
		f.Sync()
		if s, err := h.get("str"); err != nil || s != bmcError<<kcsStateOf|kcsCD|kcsOBF {
			t.Errorf("the status after the firmware took the abort: %#x, %v", s, err)
		}
	})
	t.Run("T-EMUC-051", func(t *testing.T) {
		// Each case ends in an error answer within the bounds, and the request after it is answered once the firmware catches up.
		for _, c := range []struct {
			name string
			at   int // the byte the firmware ignores: the start, a byte, the end, the last byte, the first ack of the read
		}{
			{"a stall at the start", 1},
			{"a stall in a byte", 3},
			{"a stall at the end", 4},
			{"a stall of the answer", 5},
			{"a stall in the read", 6},
		} {
			t.Run(c.name, func(t *testing.T) {
				r := newRig(t)
				rig := r.open(withKCS())
				f := r.running(rig)
				bmc := r.playKCS(f, answerTo)
				bmc.stallsAt(c.at)
				bmc.set(func() { bmc.dead = true })
				got := r.ask(rig, getDeviceID, bmc)
				if !errors.Is(got.err, ErrStalled) || got.reply.Code != CodeTimeout {
					t.Fatalf("the stalled request: %+v", got)
				}
				bmc.set(func() { bmc.dead = false })
				bmc.catchUp()
				if got = r.ask(rig, getDeviceID, nil); got.err != nil || !bytes.Equal(got.reply.Data, deviceID) {
					t.Errorf("the request after it: %+v", got)
				}
			})
		}
		t.Run("an abort of the firmware's own", func(t *testing.T) {
			r := newRig(t)
			c := r.open(withKCS())
			f := r.running(c)
			bmc := r.playKCS(f, answerTo)
			bmc.errored()
			if got := r.ask(c, getDeviceID, nil); got.err != nil || !bytes.Equal(got.reply.Data, deviceID) {
				t.Errorf("a request to a channel in its error state: %+v", got)
			}
			if codes := bmc.written(); len(codes) < 2 || codes[0] != kcsGetStatusAbort || codes[1] != kcsWriteStart {
				t.Errorf("the host wrote the codes %x, not an abort before the request", codes)
			}
		})
		t.Run("an answer too long", func(t *testing.T) {
			r := newRig(t)
			c := r.open(withKCS())
			f := r.running(c)
			long := append([]byte{7 << 2, 0x7e, 0}, bytes.Repeat([]byte{7}, maxMessage-2)...) // an answer's own head
			var asked atomic.Int32
			bmc := r.playKCS(f, func(req []byte) []byte {
				if req[1] == 0x7e {
					asked.Add(1)
					return long
				}
				return answerTo(req)
			})
			got := r.ask(c, Request{NetFn: 6, Cmd: 0x7e}, nil)
			if !errors.Is(got.err, ErrBadAnswer) || got.reply.Code != CodeFailed || asked.Load() != 1 {
				t.Fatalf("the long answer, asked %d times: %+v", asked.Load(), got)
			}
			// the host read the answer to its end, which leaves the channel idle for the next request, with no abort
			if got = r.ask(c, getDeviceID, nil); got.err != nil || !bytes.Equal(got.reply.Data, deviceID) {
				t.Errorf("the request after it: %+v", got)
			}
			if codes := bmc.written(); !bytes.Equal(codes, []byte{kcsWriteStart, kcsWriteEnd, kcsWriteStart, kcsWriteEnd}) {
				t.Errorf("the host wrote the codes %x, not those of the two requests alone", codes)
			}
		})
		t.Run("the firmware restarting in the middle", func(t *testing.T) {
			r := newRig(t)
			c := r.open(withKCS())
			f := r.running(c)
			bmc := r.playKCS(f, answerTo)
			bmc.stallsAt(3)
			done, out := make(chan struct{}), make(chan asked, 1)
			go func() {
				reply, err := c.Ask(context.Background(), getDeviceID)
				out <- asked{reply, err}
				close(done)
			}()
			go func() {
				<-bmc.stall
				bmc.restarted()
				f.FirmwareReset()
			}()
			r.drive(done, nil)
			got := <-out
			if !errors.Is(got.err, ErrRestarted) || got.reply.Code != CodeUnavailable {
				t.Fatalf("the request the restart ended: %+v", got)
			}
			if got = r.ask(c, getDeviceID, nil); got.err != nil || !bytes.Equal(got.reply.Data, deviceID) {
				t.Errorf("the request after it: %+v", got)
			}
		})
		t.Run("the message's bound ends a wait that is not at its own end", func(t *testing.T) {
			defer func(was time.Duration) { messageBound = was }(messageBound)
			messageBound = time.Second // under the wait for a byte, which a stall would end first
			r := newRig(t)
			c := r.open(withKCS())
			f := r.running(c)
			bmc := r.playKCS(f, answerTo)
			bmc.stallsAt(1)
			done, out := make(chan struct{}), make(chan asked, 1)
			go func() {
				reply, err := c.Ask(context.Background(), getDeviceID)
				out <- asked{reply, err}
				close(done)
			}()
			<-bmc.stall
			r.clk.AwaitArms(t, messageBound, 1)
			r.clk.Advance(messageBound)
			bmc.catchUp()
			r.drive(done, nil)
			got := <-out
			if !errors.Is(got.err, ErrStalled) || got.reply.Code != CodeTimeout {
				t.Fatalf("the request past the message bound: %+v %v", got, got.err)
			}
			if codes := bmc.written(); !bytes.Equal(codes, []byte{kcsWriteStart}) {
				t.Errorf("the host wrote the codes %x after the message's bound, not the start alone", codes)
			}
		})
	})
	t.Run("no firmware runs", func(t *testing.T) {
		r := newRig(t)
		c := r.open(withKCS())
		got, err := c.Ask(context.Background(), getDeviceID)
		if !errors.Is(err, ErrNotRunning) || got.Code != CodeUnavailable {
			t.Errorf("a request before a start: %+v, %v", got, err)
		}
	})
	t.Run("no interface", func(t *testing.T) {
		r := newRig(t)
		c := r.open(recipe(time.Hour))
		got, err := c.Ask(context.Background(), getDeviceID)
		if !errors.Is(err, ErrNoInband) || got.Code != CodeUnavailable {
			t.Errorf("a request of a recipe with none: %+v, %v", got, err)
		}
	})
}

func TestKCSBounds(t *testing.T) {
	const step = 5 * time.Second // the host's wait for the firmware to take or give a byte
	deviceID := []byte{0x20, 0x01, 0x02, 0x03}
	// asking sends a request in the background.
	asking := func(c *Controller) (<-chan struct{}, <-chan asked) {
		done, out := make(chan struct{}), make(chan asked, 1)
		go func() {
			reply, err := c.Ask(context.Background(), getDeviceID)
			out <- asked{reply, err}
			close(done)
		}()
		return done, out
	}
	t.Run("a byte taken late within a step is answered, with no abort", func(t *testing.T) {
		r := newRig(t)
		c := r.open(withKCS())
		bmc := r.playKCS(r.running(c), answerTo)
		bmc.stallsAt(3)
		done, out := asking(c)
		r.held(done, bmc, step-500*time.Millisecond) // the polls about the catch-up move the clock on a little more
		if got := <-out; got.err != nil || got.reply.Code != 0 {
			t.Errorf("the request: %+v", got)
		}
		if codes := bmc.written(); bytes.Contains(codes, []byte{kcsGetStatusAbort}) {
			t.Errorf("the host wrote the codes %x, an abort among them", codes)
		}
	})
	t.Run("a byte taken after a step is answered by an abort and a new start of the message", func(t *testing.T) {
		r := newRig(t)
		c := r.open(withKCS())
		bmc := r.playKCS(r.running(c), answerTo)
		bmc.stallsAt(3)
		done, out := asking(c)
		r.held(done, bmc, step)
		if got := <-out; got.err != nil || got.reply.Code != 0 {
			t.Errorf("the request: %+v", got)
		}
		want := []byte{kcsWriteStart, kcsWriteEnd, kcsGetStatusAbort, kcsWriteStart, kcsWriteEnd}
		if codes := bmc.written(); !bytes.Equal(codes, want) {
			t.Errorf("the host wrote the codes %x, want %x", codes, want)
		}
	})
	t.Run("a byte held back in the read state", func(t *testing.T) {
		// The firmware takes the byte that asks for its answer, or its status, and moves to its read state, but gives the byte
		// late: the host waits for it, and reads nothing before it.
		for _, c := range []struct {
			name    string
			aborted bool          // the channel is in its error state before the request, which an abort recovers
			status  bool          // the abort's status is held back, not the answer
			late    time.Duration // after the host began to wait
			want    []byte
		}{
			{"an answer within a step", false, false, step - 500*time.Millisecond, []byte{kcsWriteStart, kcsWriteEnd}},
			{"an answer after a step, which the host aborts and asks again", false, false, step,
				[]byte{kcsWriteStart, kcsWriteEnd, kcsGetStatusAbort, kcsWriteStart, kcsWriteEnd}},
			{"an abort's status within a step", true, true, step - 500*time.Millisecond,
				[]byte{kcsGetStatusAbort, kcsWriteStart, kcsWriteEnd}},
		} {
			t.Run(c.name, func(t *testing.T) {
				r := newRig(t)
				rig := r.open(withKCS())
				bmc := r.playKCS(r.running(rig), answerTo)
				if c.aborted {
					bmc.errored()
				}
				bmc.set(func() { bmc.lateAnswer, bmc.lateStatus = !c.status, c.status })
				done, out := asking(rig)
				r.held(done, bmc, c.late)
				if got := <-out; got.err != nil || !bytes.Equal(got.reply.Data, deviceID) {
					t.Errorf("the request: %+v", got)
				}
				if codes := bmc.written(); !bytes.Equal(codes, c.want) {
					t.Errorf("the host wrote the codes %x, want %x", codes, c.want)
				}
				if n := bmc.readsEarly(); n != 0 {
					t.Errorf("the host asked for %d reads before the firmware gave its byte", n)
				}
			})
		}
	})
	t.Run("a channel astray in the answer or the abort is aborted at once, and the request answered", func(t *testing.T) {
		for _, c := range []struct {
			name    string
			aborted bool // the channel is in its error state before the request
			at      int  // the byte the firmware takes into its error state
			want    []byte
		}{
			{"the first read of the answer", false, 6,
				[]byte{kcsWriteStart, kcsWriteEnd, kcsGetStatusAbort, kcsWriteStart, kcsWriteEnd}},
			{"the abort's zero byte", true, 2, []byte{kcsGetStatusAbort, kcsGetStatusAbort, kcsWriteStart, kcsWriteEnd}},
			{"the abort's read of its status", true, 3, []byte{kcsGetStatusAbort, kcsGetStatusAbort, kcsWriteStart, kcsWriteEnd}},
		} {
			t.Run(c.name, func(t *testing.T) {
				r := newRig(t)
				rig := r.open(withKCS())
				bmc := r.playKCS(r.running(rig), answerTo)
				if c.aborted {
					bmc.errored()
				}
				bmc.straysAt(c.at)
				start := r.clk.Now()
				if got := r.ask(rig, getDeviceID, nil); got.err != nil || !bytes.Equal(got.reply.Data, deviceID) {
					t.Errorf("the request: %+v", got)
				}
				if codes := bmc.written(); !bytes.Equal(codes, c.want) {
					t.Errorf("the host wrote the codes %x, want %x", codes, c.want)
				}
				if took := r.clk.Now().Sub(start); took >= step {
					t.Errorf("the request took %v, a wait for a step among it", took)
				}
			})
		}
	})
	t.Run("a start never taken in time fails the message at its third, within three steps", func(t *testing.T) {
		r := newRig(t)
		c := r.open(withKCS())
		bmc := r.playKCS(r.running(c), answerTo)
		bmc.set(func() { bmc.starts = true })
		start := r.clk.Now()
		done, out := asking(c)
		r.held(done, bmc, step+time.Millisecond)
		if got := <-out; !errors.Is(got.err, ErrStalled) || got.reply.Code != CodeTimeout {
			t.Errorf("the request: %+v", got)
		}
		want := []byte{kcsWriteStart, kcsGetStatusAbort, kcsWriteStart, kcsGetStatusAbort, kcsWriteStart}
		if codes := bmc.written(); !bytes.Equal(codes, want) {
			t.Errorf("the host wrote the codes %x, want %x", codes, want)
		}
		if took := r.clk.Now().Sub(start); took < 3*step || took >= 4*step || took >= messageBound {
			t.Errorf("the request ended %v after it began, not after three steps' waits", took)
		}
	})
	t.Run("a byte the firmware never takes fails the message when the third wait for it runs out", func(t *testing.T) {
		r := newRig(t)
		c := r.open(withKCS())
		bmc := r.playKCS(r.running(c), answerTo)
		bmc.stallsAt(1)
		bmc.set(func() { bmc.dead = true })
		done, out := asking(c)
		<-bmc.stall
		// the waits before the start, before its write, and for its taking; then the waits to write each abort
		for _, armed := range []int{3, 4, 5} {
			r.clk.AwaitArms(t, step, armed)
			r.clk.Advance(step)
		}
		select {
		case <-done:
		case <-time.After(failsafe):
			t.Fatal("the request did not end at its third failed wait")
		}
		if got := <-out; !errors.Is(got.err, ErrStalled) || got.reply.Code != CodeTimeout {
			t.Errorf("the request: %+v", got)
		}
		if n := r.clk.Armed(step); n != 5 {
			t.Errorf("the host waited %d times for a step, not 5", n)
		}
		if codes := bmc.written(); !bytes.Equal(codes, []byte{kcsWriteStart}) {
			t.Errorf("the host wrote the codes %x to a firmware that took none of them", codes)
		}
	})
	t.Run("a start the firmware does not take as a write is no answer", func(t *testing.T) {
		r := newRig(t)
		c := r.open(withKCS())
		bmc := r.playKCS(r.running(c), answerTo)
		bmc.set(func() { bmc.astray = true })
		if got := r.ask(c, getDeviceID, nil); !errors.Is(got.err, ErrBadAnswer) || got.reply.Code != CodeFailed {
			t.Fatalf("the request: %+v", got)
		}
		// each start is recovered from as a stall is, until the third
		want := []byte{kcsWriteStart, kcsGetStatusAbort, kcsWriteStart, kcsGetStatusAbort, kcsWriteStart}
		if codes := bmc.written(); !bytes.Equal(codes, want) {
			t.Errorf("the host wrote the codes %x, want %x", codes, want)
		}
		bmc.set(func() { bmc.astray = false })
		if got := r.ask(c, getDeviceID, nil); got.err != nil || got.reply.Code != 0 {
			t.Errorf("the request after it: %+v", got)
		}
	})
	t.Run("a restart seen at a write sends the firmware nothing more of the message", func(t *testing.T) {
		r := newRig(t)
		c := r.open(withKCS())
		f := r.running(c)
		bmc := r.playKCS(f, answerTo)
		f.ResetAtSet("str3")
		if got := r.ask(c, getDeviceID, nil); !errors.Is(got.err, ErrRestarted) || got.reply.Code != CodeUnavailable {
			t.Fatalf("the request the restart ended: %+v", got)
		}
		if got := r.ask(c, getDeviceID, nil); got.err != nil || got.reply.Code != 0 {
			t.Fatalf("the request after it: %+v", got)
		}
		if codes := bmc.written(); !bytes.Equal(codes, []byte{kcsWriteStart, kcsWriteEnd}) {
			t.Errorf("the firmware was written the codes %x, not those of the one request after its restart", codes)
		}
	})
}

func TestAsk(t *testing.T) {
	// Which of two waiting requests queues first is not observable, so the order is not pinned here.
	t.Run("one request at a time: each waits for the one before it, and each is answered whole", func(t *testing.T) {
		r := newRig(t)
		turned := make(chan struct{}, 8)
		cfg := r.config(withKCS())
		cfg.onTurn = func() { turned <- struct{}{} }
		c := r.openWith(cfg)
		var mu sync.Mutex
		var took []byte
		bmc := r.playKCS(r.running(c), func(req []byte) []byte {
			cmd := req[len(req)-1] // of requests that ran into each other, whatever came last
			mu.Lock()
			took = append(took, cmd)
			mu.Unlock()
			return []byte{(req[0]>>2 + 1) << 2, cmd, 0, cmd}
		})
		bmc.stallsAt(1)
		var wg sync.WaitGroup
		got := make([]asked, 3)
		ask := func(i int) {
			wg.Go(func() {
				reply, err := c.Ask(context.Background(), Request{NetFn: 6, Cmd: byte(0x40 + i)})
				got[i] = asked{reply, err}
			})
			select {
			case <-turned:
			case <-time.After(failsafe):
				t.Fatalf("request %d never took its turn", i)
			}
		}
		ask(0)
		<-bmc.stall // the first is under way
		ask(1)
		ask(2)
		done := make(chan struct{})
		go func() {
			wg.Wait()
			close(done)
		}()
		bmc.catchUp()
		r.drive(done, nil)
		for i, g := range got {
			if g.err != nil || g.reply.Code != 0 || !bytes.Equal(g.reply.Data, []byte{byte(0x40 + i)}) {
				t.Errorf("request %d: %+v", i, g)
			}
		}
		mu.Lock()
		defer mu.Unlock()
		slices.Sort(took[min(1, len(took)):])
		if !bytes.Equal(took, []byte{0x40, 0x41, 0x42}) {
			t.Errorf("the firmware took the requests %x, not the first and then each of the others once", took)
		}
	})
	t.Run("a request while the emulator's monitor is still being brought up is refused, as of no run", func(t *testing.T) {
		r := newRig(t)
		c := r.open(withKCS())
		r.prog.Configure(r.prog.Path, qemutest.Conf{Hang: "greeting"})
		armed := r.clk.Armed(monitorBound)
		c.Start()
		f := r.prog.Next()
		r.clk.AwaitArms(t, monitorBound, armed+1) // the run is the current one, and waits for its monitor's greeting
		first, done := make(chan asked, 1), make(chan struct{})
		var stop atomic.Bool
		gone, cancel := context.WithCancel(context.Background())
		cancel()
		go func() {
			defer close(done)
			got, err := c.Ask(context.Background(), Request{NetFn: 6, Cmd: 1})
			first <- asked{got, err}
			// Requests go on, with nothing that the race detector sees ordering them before the monitor's bringing up.
			for !stop.Load() {
				_, _ = c.Ask(gone, Request{NetFn: 6, Cmd: 1})
			}
		}()
		if got := <-first; !errors.Is(got.err, ErrNotRunning) || got.reply.Code != CodeUnavailable {
			t.Errorf("Ask: %+v", got)
		}
		f.Tell(map[string]any{"send": json.RawMessage(greets)})
		f.Tell(map[string]any{"send": json.RawMessage(`{"return": {}, "id": 1}`)})
		r.clk.AwaitArms(t, monitorBound, armed+2) // the monitor is up and the run goes on to its first command
		stop.Store(true)
		<-done
	})
	t.Run("a request longer than a message is refused, and one that fits is sent", func(t *testing.T) {
		r := newRig(t)
		c := r.open(withKCS())
		var took atomic.Int32
		r.playKCS(r.running(c), func(req []byte) []byte {
			took.Add(1)
			return answerTo(req)
		})
		over := Request{NetFn: 6, Cmd: 0x7f, Data: make([]byte, maxMessage-1)}
		if got := r.ask(c, over, nil); !errors.Is(got.err, ErrBadAnswer) || got.reply.Code != CodeFailed {
			t.Errorf("a request of %d bytes: %+v", maxMessage+1, got)
		}
		fits := Request{NetFn: 6, Cmd: 0x7f, Data: make([]byte, maxMessage-2)}
		if got := r.ask(c, fits, nil); got.err != nil || got.reply.Code != 0xc1 {
			t.Errorf("a request of %d bytes: %+v", maxMessage, got)
		}
		if n := took.Load(); n != 1 {
			t.Errorf("the firmware took %d requests, not the one that fits", n)
		}
	})
}

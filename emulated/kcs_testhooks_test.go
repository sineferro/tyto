// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package emulated

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sineferro/libhootl/ipmi"
	"github.com/sineferro/libhootl/testing/await"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
)

// greets is a monitor's greeting, as a test sends it for a fake that gives none of its own.
const greets = `{"QMP": {"version": {"qemu": {"micro": 0, "minor": 0, "major": 9}, "package": ""}, "capabilities": []}}`

// The states and codes of the KCS interface that a firmware's side plays.
const (
	bmcIdle  = 0
	bmcRead  = 1
	bmcWrite = 2
	bmcError = 3

	kcsStateOf        = 6 // the state's place in the status register
	kcsGetStatusAbort = 0x60
	kcsWriteStart     = 0x61
	kcsWriteEnd       = 0x62
	kcsRead           = 0x68
)

// The host's timers, by which a test knows what it waits for: between two looks at the status, and for a step.
const (
	kcsPoll = 10 * time.Millisecond
	kcsStep = 5 * time.Second
)

// kcsBMC is the firmware's side of the KCS channel 3, played over the registers of the fake: it takes each byte the host
// writes and answers it as the interface's rules have the firmware do. handle is the firmware's software, which gives the
// answer to a request. A byte that stallAt names, counted from 1 over all the host writes, is taken by no one, once, until
// catchUp.
type kcsBMC struct {
	f      *qemutest.Proc
	handle func(req []byte) []byte
	stall  chan struct{} // gets a value as the firmware holds back what it does next
	settle chan chan struct{}
	late   func() // what it held back, done at catchUp
	dead   bool   // the firmware does not catch up
	codes  []byte // the control codes the host wrote, in order
	// The next answer's first byte is held back: the firmware takes the byte that asks for it and moves to its read state, and
	// gives the byte only at catchUp. An abort drops it.
	lateAnswer bool
	// trips has the firmware go to its error state once, after the first byte of an answer.
	trips bool

	mu      sync.Mutex
	state   uint32
	buf     []byte
	ending  bool
	out     []byte
	sent    int
	writes  int
	stallAt int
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
	if b.writes == b.stallAt {
		b.stallAt, b.late = 0, func() { b.apply(w) }
		b.stall <- struct{}{}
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

// give has the firmware, in its read state, give the first byte of its answer: at once, or, for a late one, only at catchUp.
func (b *kcsBMC) give(odr uint32) {
	if !b.lateAnswer {
		b.say(odr)
		return
	}
	b.lateAnswer = false
	b.f.LPCReply("3", true, b.state<<kcsStateOf, nil)
	b.late = func() { b.f.LPCReply("3", false, b.state<<kcsStateOf, &odr) }
	b.stall <- struct{}{}
}

func (b *kcsBMC) apply(w qemutest.LPCWrite) {
	b.late = nil
	switch {
	case w.Command && w.Byte == kcsGetStatusAbort:
		b.state, b.buf, b.ending, b.out, b.sent = bmcError, nil, false, nil, 0
		b.say(0)
	case w.Command && w.Byte == kcsWriteStart:
		b.state, b.buf, b.ending = bmcWrite, nil, false
		b.say(0)
	case w.Command && w.Byte == kcsWriteEnd:
		b.ending = true
		b.say(0)
	case b.state == bmcError && !w.Command && w.Byte == 0:
		b.state = bmcRead
		b.say(0x01) // the status of an abort
	case b.state == bmcError && !w.Command && w.Byte == kcsRead:
		b.state = bmcIdle
		b.say(0)
	case b.state == bmcWrite && !w.Command && !b.ending:
		b.buf = append(b.buf, w.Byte)
		b.say(0)
	case b.state == bmcWrite && !w.Command && b.ending:
		b.buf = append(b.buf, w.Byte)
		b.out, b.sent, b.state = b.handle(b.buf), 0, bmcRead
		b.give(uint32(b.out[0]))
	case b.state == bmcRead && !w.Command && w.Byte == kcsRead && b.trips:
		b.trips, b.state = false, bmcError
		b.say(0)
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

var getDeviceID = ipmi.Request{NetFn: 6, Command: 1}

// drive advances the controller's clock for what waits on it until done has a value: a poll by the step of a poll, and, once a
// dead firmware has stalled, by the whole of the wait for a step, so that the wait is the one that ends.
func (r *rig) drive(done <-chan struct{}, bmc *kcsBMC) {
	r.t.Helper()
	r.held(done, bmc, 0)
}

// held is drive with a firmware that is not dead giving what it holds back late after the host's wait for it began. Every wait
// on a dead one is let run out, with a poll's step between two of them: a command of the monitor that the host had under way as
// one ended is answered before the next, and no command sees the clock pass its own timeout.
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
			case stalled && n > after && !bmc.dead: // it gives its byte once the host has polled again
				r.clk.Advance(late)
				r.armedPast(kcsPoll, done, n)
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

// armedPast returns once the host has armed a wait of d past the n-th, or its request is done.
func (r *rig) armedPast(d time.Duration, done <-chan struct{}, n int) {
	r.t.Helper()
	for {
		have, sig := r.clk.Seen(d)
		if have > n {
			return
		}
		select {
		case <-done:
			return
		case <-sig:
		case <-time.After(failsafe):
			r.t.Fatalf("the host never armed a new wait of %v", d)
		}
	}
}

type asked struct {
	reply ipmi.Answer
	err   error
}

// ask sends the request in the background, and drives the clock until it has an answer.
func (r *rig) ask(c *Controller, rq ipmi.Request, bmc *kcsBMC) asked {
	r.t.Helper()
	return r.overKCS(bmc, func() (ipmi.Answer, error) { return c.Ask(context.Background(), rq, false) })
}

// overKCS runs ask in the background and drives the clock as ask does.
func (r *rig) overKCS(bmc *kcsBMC, ask func() (ipmi.Answer, error)) asked {
	r.t.Helper()
	done, out := make(chan struct{}), make(chan asked, 1)
	go func() {
		reply, err := ask()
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
			if got.err != nil || got.reply.Completion != 0 || !bytes.Equal(got.reply.Data, deviceID) {
				t.Fatalf("request %d: %+v", i, got)
			}
		}
		got := r.ask(c, ipmi.Request{NetFn: 6, Command: 0x7f, Data: []byte{1, 2, 3}}, nil)
		if got.err != nil || got.reply.Completion != 0xc1 || len(got.reply.Data) != 0 {
			t.Errorf("a command the firmware does not know: %+v", got)
		}
	})
	t.Run("T-EMUC-051", func(t *testing.T) {
		// Each case ends in an error answer within the bounds, and the request after it is answered once the firmware catches up.
		t.Run("a stall in a byte", func(t *testing.T) {
			r := newRig(t)
			c := r.open(withKCS())
			bmc := r.playKCS(r.running(c), answerTo)
			bmc.stallsAt(3)
			bmc.set(func() { bmc.dead = true })
			got := r.ask(c, getDeviceID, bmc)
			if !errors.Is(got.err, ErrStalled) || errors.Is(got.err, ErrUntaken) || got.reply.Completion != CodeTimeout {
				t.Fatalf("the stalled request: %+v", got)
			}
			bmc.set(func() { bmc.dead = false })
			bmc.catchUp()
			if got = r.ask(c, getDeviceID, nil); got.err != nil || !bytes.Equal(got.reply.Data, deviceID) {
				t.Errorf("the request after it: %+v", got)
			}
		})
		t.Run("after an error in the answer only a request that may be carried out twice is sent again", func(t *testing.T) {
			for once, times := range map[bool]int32{false: 2, true: 1} {
				r := newRig(t)
				c := r.open(withKCS())
				var took atomic.Int32
				bmc := r.playKCS(r.running(c), func(req []byte) []byte { took.Add(1); return answerTo(req) })
				bmc.set(func() { bmc.trips = true })
				got := r.overKCS(nil, func() (ipmi.Answer, error) { return c.Ask(context.Background(), getDeviceID, once) })
				if took.Load() != times || (got.err != nil) != once {
					t.Errorf("once %t: the firmware took it %d times, want %d: %+v", once, took.Load(), times, got)
				}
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
			got := r.ask(c, ipmi.Request{NetFn: 6, Command: 0x7e}, nil)
			if !errors.Is(got.err, ErrBadAnswer) || got.reply.Completion != CodeFailed || asked.Load() != 1 {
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
				reply, err := c.Ask(context.Background(), getDeviceID, false)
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
			if !errors.Is(got.err, ErrRestarted) || got.reply.Completion != CodeUnavailable {
				t.Fatalf("the request the restart ended: %+v", got)
			}
			if got = r.ask(c, getDeviceID, nil); got.err != nil || !bytes.Equal(got.reply.Data, deviceID) {
				t.Errorf("the request after it: %+v", got)
			}
		})
		t.Run("the message's bound ends a wait that is not at its own end", func(t *testing.T) {
			defer lowered.Store(0)
			lowered.Store(int64(time.Second)) // under the wait for a byte, which a stall would end first
			r := newRig(t)
			c := r.open(withKCS())
			f := r.running(c)
			bmc := r.playKCS(f, answerTo)
			bmc.stallsAt(1)
			done, out := make(chan struct{}), make(chan asked, 1)
			go func() {
				reply, err := c.Ask(context.Background(), getDeviceID, false)
				out <- asked{reply, err}
				close(done)
			}()
			<-bmc.stall
			r.clk.AwaitArms(t, messageBound(), 1)
			r.clk.Advance(messageBound())
			bmc.catchUp()
			r.drive(done, nil)
			got := <-out
			if !errors.Is(got.err, ErrStalled) || got.reply.Completion != CodeTimeout {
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
		got, err := c.Ask(context.Background(), getDeviceID, false)
		if !errors.Is(err, ErrNotRunning) || got.Completion != CodeUnavailable {
			t.Errorf("a request before a start: %+v, %v", got, err)
		}
	})
	t.Run("no interface", func(t *testing.T) {
		r := newRig(t)
		c := r.open(recipe(time.Hour))
		got, err := c.Ask(context.Background(), getDeviceID, false)
		if !errors.Is(err, ErrNoInband) || got.Completion != CodeUnavailable {
			t.Errorf("a request of a recipe with none: %+v, %v", got, err)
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
				reply, err := c.Ask(context.Background(), ipmi.Request{NetFn: 6, Command: byte(0x40 + i)}, false)
				got[i] = asked{reply, err}
			})
			await.Within(t, turned, fmt.Sprintf("the turn of request %d", i))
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
			if g.err != nil || g.reply.Completion != 0 || !bytes.Equal(g.reply.Data, []byte{byte(0x40 + i)}) {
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
		greeted, armed := r.clk.Armed(greetBound), r.clk.Armed(monitorArm)
		c.Start()
		f := r.prog.Next()
		r.clk.AwaitArms(t, greetBound, greeted+1) // the run is the current one, and waits for its monitor's greeting
		first, done := make(chan asked, 1), make(chan struct{})
		var stop atomic.Bool
		gone, cancel := context.WithCancel(context.Background())
		cancel()
		go func() {
			defer close(done)
			got, err := c.Ask(context.Background(), ipmi.Request{NetFn: 6, Command: 1}, false)
			first <- asked{got, err}
			// Requests go on, with nothing that the race detector sees ordering them before the monitor's bringing up.
			for !stop.Load() {
				_, _ = c.Ask(gone, ipmi.Request{NetFn: 6, Command: 1}, false)
			}
		}()
		if got := <-first; !errors.Is(got.err, ErrNotRunning) || got.reply.Completion != CodeUnavailable {
			t.Errorf("Ask: %+v", got)
		}
		f.Tell(map[string]any{"send": json.RawMessage(greets)})
		f.Tell(map[string]any{"send": json.RawMessage(`{"return": {}, "id": 1}`)})
		r.clk.AwaitArms(t, monitorArm, armed+1) // the monitor is up and the run goes on to its first command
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
		over := ipmi.Request{NetFn: 6, Command: 0x7f, Data: make([]byte, maxMessage-1)}
		if got := r.ask(c, over, nil); !errors.Is(got.err, ErrBadAnswer) || got.reply.Completion != CodeFailed {
			t.Errorf("a request of %d bytes: %+v", maxMessage+1, got)
		}
		fits := ipmi.Request{NetFn: 6, Command: 0x7f, Data: make([]byte, maxMessage-2)}
		if got := r.ask(c, fits, nil); got.err != nil || got.reply.Completion != 0xc1 {
			t.Errorf("a request of %d bytes: %+v", maxMessage, got)
		}
		if n := took.Load(); n != 1 {
			t.Errorf("the firmware took %d requests, not the one that fits", n)
		}
	})
}

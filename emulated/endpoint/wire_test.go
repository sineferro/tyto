// SPDX-License-Identifier: BSD-3-Clause

package endpoint

import (
	"bytes"
	"context"
	"io"
	"net"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/tyto/emulated/mctp"
	"github.com/sineferro/tyto/emulated/pldm"
)

// bus is the emulator's controller socket: it answers each request of the protocol by what answer says, and records it.
type bus struct {
	got    chan [2]byte
	answer func(req [2]byte) (byte, bool) // false: none
	dials  int
	closed chan struct{}
}

func newBus() *bus {
	return &bus{got: make(chan [2]byte, 1024), closed: make(chan struct{}, 16),
		answer: func([2]byte) (byte, bool) { return 0, true }}
}

func (b *bus) dial(context.Context) (net.Conn, error) {
	b.dials++
	ours, theirs := net.Pipe()
	answer := b.answer
	go func() {
		defer func() { b.closed <- struct{}{} }()
		var req [2]byte
		for {
			if _, err := io.ReadFull(theirs, req[:]); err != nil {
				return
			}
			b.got <- req
			if req[0] == 'p' {
				continue
			}
			if v, ok := answer(req); ok {
				if _, err := theirs.Write([]byte{v}); err != nil {
					return
				}
			}
		}
	}()
	return ours, nil
}

// sent is the requests up to and with the next stop.
func (b *bus) sent(t *testing.T) (out [][2]byte) {
	t.Helper()
	for {
		select {
		case r := <-b.got:
			if out = append(out, r); r[0] == 'p' {
				return out
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("no stop after %v", out)
		}
	}
}

func TestWire(t *testing.T) {
	frame := []byte{0x0f, 5, 0x3b, 1, 0, 9, 0xc8, 0x77}
	ctx := t.Context()
	t.Run("T-EMUC-142", func(t *testing.T) {
		t.Run("a frame is written to the controller's address, byte by byte", func(t *testing.T) {
			b := newBus()
			w := &Wire{Clock: clock.NewDriven(time.Unix(0, 0)), Dial: b.dial, To: bmcAddr}
			for range 2 {
				if err := w.Send(ctx, frame); err != nil {
					t.Fatal(err)
				}
				got := b.sent(t)
				want := [][2]byte{{'W', bmcAddr}}
				for _, c := range frame {
					want = append(want, [2]byte{'w', c})
				}
				want = append(want, [2]byte{'p', 0})
				if len(got) != len(want) || !bytes.Equal(flat(got), flat(want)) {
					t.Errorf("sent %v", got)
				}
			}
			if b.dials != 1 {
				t.Errorf("%d dials", b.dials)
			}
		})
		t.Run("a refused start drops the frame and keeps the connection", func(t *testing.T) {
			b := newBus()
			b.answer = func(r [2]byte) (byte, bool) { return 1, true }
			w := &Wire{Clock: clock.NewDriven(time.Unix(0, 0)), Dial: b.dial, To: bmcAddr}
			if err := w.Send(ctx, frame); err != errRefused {
				t.Fatalf("Send = %v", err)
			}
			if got := b.sent(t); len(got) != 2 {
				t.Errorf("sent %v", got)
			}
		})
		t.Run("an answer past 2 s drops the frame, disconnects, and dials again 100 ms later", func(t *testing.T) {
			b := newBus()
			b.answer = func([2]byte) (byte, bool) { return 0, false }
			clk := clock.NewDriven(time.Unix(0, 0))
			w := &Wire{Clock: clk, Dial: b.dial, To: bmcAddr}
			done := make(chan error, 1)
			go func() { done <- w.Send(ctx, frame) }()
			<-b.got
			clk.Advance(2*time.Second - time.Nanosecond)
			select {
			case err := <-done:
				t.Fatalf("ended early: %v", err)
			default:
			}
			clk.Advance(time.Nanosecond)
			if err := <-done; err != errSlow {
				t.Fatalf("Send = %v", err)
			}
			<-b.closed
			b.answer = func([2]byte) (byte, bool) { return 0, true }
			go func() { done <- w.Send(ctx, frame) }()
			if err := clk.BlockUntil(1, 10*time.Second); err != nil {
				t.Fatal(err)
			}
			if b.dials != 1 {
				t.Fatal("dialled before the pause")
			}
			clk.Advance(100 * time.Millisecond)
			if err := <-done; err != nil || b.dials != 2 {
				t.Fatalf("Send = %v after %d dials", err, b.dials)
			}
		})
		t.Run("a full queue refuses the next frame's first byte", func(t *testing.T) {
			u := newUpdater(t)
			f := getEID(t)
			for i := range 8 {
				if !u.write(f) {
					t.Fatalf("frame %d refused", i)
				}
			}
			if !u.e.Start(false) {
				t.Fatal("the address was refused")
			}
			if u.e.Write(f[0]) {
				t.Error("the first byte of a ninth frame was taken")
			}
			u.e.Stop()
			u.pump()
			if n := len(u.got()); n != 8 {
				t.Errorf("%d answers", n)
			}
			u.dropped(errQueue, 1)
		})
		t.Run("the target answers while the device waits on the controller", func(t *testing.T) {
			u := newUpdater(t)
			release := make(chan struct{})
			waiting := make(chan struct{})
			ctx, cancel := context.WithCancel(ctx)
			done := make(chan struct{})
			go func() {
				defer close(done)
				u.e.Run(ctx, clock.NewDriven(u.now), func(context.Context, []byte) error {
					waiting <- struct{}{}
					<-release
					return nil
				})
			}()
			u.write(getEID(t))
			<-waiting
			if !u.write(getEID(t)) {
				t.Error("the target waited for the send")
			}
			close(release)
			<-waiting
			cancel()
			<-done
		})
		t.Run("Run sends an unanswered request again when its time comes", func(t *testing.T) {
			u := newUpdater(t)
			clk := clock.NewDriven(u.now)
			ctx, cancel := context.WithCancel(ctx)
			done := make(chan struct{})
			sends := make(chan []byte, 16)
			u.to(2, 0)
			go func() {
				defer close(done)
				u.e.Run(ctx, clk, func(_ context.Context, f []byte) error {
					sends <- bytes.Clone(f)
					return nil
				})
			}()
			defer func() { cancel(); <-done }()
			next := func() []byte {
				t.Helper()
				select {
				case f := <-sends:
					return f
				case <-time.After(10 * time.Second):
					t.Fatal("nothing was sent")
				}
				return nil
			}
			u.inst++
			u.deliverQueued(u.msg(mctp.TypePLDM, request(u.inst, pldm.TypeUpdate, pldm.CmdUpdateComponent,
				updateComponent(1, 100, str("2.0")))))
			next() // the answer
			asked := next()
			if err := clk.BlockUntil(1, 10*time.Second); err != nil {
				t.Fatal(err)
			}
			clk.Advance(2 * time.Second)
			if got := next(); !bytes.Equal(got, asked) {
				t.Errorf("sent %x, want the request again %x", got, asked)
			}
		})
		t.Run("ApplyComplete goes when the machine tells that the image landed", func(t *testing.T) {
			u := newUpdater(t)
			u.to(5, 100)
			ctx, cancel := context.WithCancel(ctx)
			done := make(chan struct{})
			sends := make(chan []byte, 16)
			go func() {
				defer close(done)
				u.e.Run(ctx, clock.NewDriven(u.now), func(_ context.Context, f []byte) error {
					sends <- bytes.Clone(f)
					return nil
				})
			}()
			defer func() { cancel(); <-done }()
			u.part.state = State{Active: "1.0", Pending: "2.0"}
			u.e.Changed()
			select {
			case b := <-sends:
				f, err := mctp.DecodeFrame(bmcAddr, b)
				if err != nil {
					t.Fatal(err)
				}
				m, _, err := u.re.Add(f, u.now)
				if err != nil {
					t.Fatal(err)
				}
				if s := u.one(u.sort([]mctp.Message{m}), pldm.CmdApplyComplete); !bytes.Equal(s.data, []byte{0, 0, 0}) {
					t.Errorf("%x", s.data)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("nothing was sent")
			}
		})
		t.Run("a send that fails is counted", func(t *testing.T) {
			u := newUpdater(t)
			ctx, cancel := context.WithCancel(ctx)
			done := make(chan struct{})
			tried := make(chan struct{})
			go func() {
				defer close(done)
				u.e.Run(ctx, clock.NewDriven(u.now), func(context.Context, []byte) error {
					tried <- struct{}{}
					return errSlow
				})
			}()
			// A send is counted once it has returned, which the next send shows.
			for range 3 {
				u.write(getEID(t))
				<-tried
			}
			cancel()
			<-done
			if n := u.e.dropped(errSlow); n < 2 {
				t.Errorf("%d failures counted", n)
			}
		})
	})
}

func flat(r [][2]byte) []byte {
	var out []byte
	for _, x := range r {
		out = append(out, x[0], x[1])
	}
	return out
}

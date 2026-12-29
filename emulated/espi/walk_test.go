// SPDX-License-Identifier: BSD-3-Clause

package espi

import (
	"encoding/binary"
	"fmt"
	"io"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/emulated/espi/espitest"
)

// farEnd is the far end of a walk: the levels of the host's wires, and what it has yet to say. It takes each message at once, and
// answers when it is asked to.
type farEnd struct {
	sleep, reset byte
	master       bool
	quiet        bool // the firmware acknowledges no warning
	says         []frame
	went         []string
}

func (c *farEnd) state() frame {
	f := upState(1)
	v := uint32(0x1133)
	if c.master {
		v |= busMaster
	}
	binary.LittleEndian.PutUint32(f.body[8:], v)
	return f
}

// takes has it take what the host sent, and is what is wrong with the wires on the way, "" for nothing: a computer without
// its power is held in its reset, with its bus told so.
func (c *farEnd) takes(sent []frame) (wrong string) {
	for _, f := range sent {
		switch f.kind {
		case typeConfig:
			if binary.LittleEndian.Uint16(f.body) == regPeripheral {
				c.master = binary.LittleEndian.Uint32(f.body[2:])&busMaster != 0
			}
			c.says = append(c.says, c.state())
		case typeWires:
			for i := 0; i < len(f.body); i += 2 {
				g, mask, level := f.body[i], f.body[i+1]>>4, f.body[i+1]&0x0f
				c.went = append(c.went, fmt.Sprintf("%02x:%x=%x", g, mask, level))
				switch g {
				case groupSleep:
					c.sleep = c.sleep&^mask | level&mask
				case groupReset:
					was := c.reset
					if c.reset = c.reset&^mask | level&mask; was&^c.reset&platformReset != 0 {
						c.master = false
						c.says = append(c.says, c.state())
					}
				case groupWarn:
					if level&mask&resetWarning != 0 && !c.quiet {
						c.says = append(c.says, frame{typeWires, []byte{groupFirmware, resetAcknowledged<<4 | resetAcknowledged}})
					}
				}
				if c.sleep != sleepS3|sleepS4|sleepS5 && c.reset != 0 {
					wrong = fmt.Sprintf("the sleep wires at %03b and those of the reset at %02b, after %v",
						c.sleep, c.reset, c.went)
				}
			}
		}
	}
	return wrong
}

// The computer goes through its power, resets and cycles at any time, whatever the wires are at.
func TestWalk(t *testing.T) {
	at := map[Power][2]byte{Off: {0, 0}, Starting: {7, 0}, On: {7, 3}}
	t.Run("the wires end at the computer, whatever it did on the way", func(t *testing.T) {
		for seed := range uint64(200) {
			r := rand.New(rand.NewPCG(seed, 0)) //nolint:gosec // the same walk each time
			f, c := newFar(40), &farEnd{quiet: seed%4 == 0}
			now := Computer{Power: Power(r.IntN(3))}
			f.h.Set(now)
			f.h.begin()
			f.step(t)
			c.says = []frame{hello{version: version, id: 7}.frame(), c.state()}
			// goes has the far end say all that waits, and the host do what it then can.
			goes := func() {
				for len(c.says) > 0 {
					said := c.says[0]
					c.says = c.says[1:]
					if err := f.h.take(said); err != nil {
						t.Fatal(err)
					}
					if wrong := c.takes(f.step(t)); wrong != "" {
						t.Fatalf("walk %d: %s", seed, wrong)
					}
				}
				if wrong := c.takes(f.step(t)); wrong != "" {
					t.Fatalf("walk %d: %s", seed, wrong)
				}
			}
			for range 40 {
				switch r.IntN(6) {
				case 0:
					p := Power(r.IntN(3))
					if p < now.Power { // it goes there by way of off
						now.Cycles++
					}
					now.Power = p
				case 1:
					now.Resets++
				case 2:
					now.Resets++
					now.Cycles++
				case 3:
					f.now = f.now.Add(resetHold / 2)
				default:
					goes()
				}
				f.h.Set(now)
			}
			for range 20 { // each wait of the host's is over within a bound
				f.now = f.now.Add(stepBound)
				goes()
			}
			if got := [2]byte{c.sleep, c.reset & 3}; got != at[now.Power] || f.h.shown != now || f.h.phase != still {
				t.Errorf("walk %d: the wires are %v for %+v, after %v", seed, got, now, c.went)
			}
		}
	})
}

// A controller whose reset the host has let go, and that says that it is in its reset, is told all again once it is out.
func TestUnreleased(t *testing.T) {
	t.Run("its wires are told anew and nothing waits for it", func(t *testing.T) {
		f, c := newFar(40), &farEnd{quiet: true}
		held := func() frame { s := c.state(); s.body[0] = 0; return s }
		says := func(s frame) []frame {
			t.Helper()
			if err := f.h.take(s); err != nil {
				t.Fatal(err)
			}
			sent := f.step(t)
			c.takes(sent)
			return sent
		}
		f.h.Set(Computer{Power: On})
		f.h.begin()
		f.step(t)
		says(hello{version: version, id: 7}.frame())
		says(c.state())
		says(c.state())
		f.h.Set(Computer{Power: On, Resets: 1})
		f.step(t) // the warning
		if got := of(says(held()), typeReset); len(got) != 1 || got[0][0] != 1 {
			t.Errorf("the host says % x of the reset, want its end", got)
		}
		if got := says(held()); len(got) != 0 {
			t.Errorf("the host says %v to a controller that stays in its reset", got)
		}
		if _, due := f.h.step(f.now.Add(2 * stepBound)); !due.IsZero() {
			t.Errorf("it waits until %v for a controller that is in its reset", due)
		}
		c.went = nil
		says(c.state())
		says(c.state())
		if f.h.phase != still || f.h.shown != f.h.want || c.reset != susStat|platformReset || len(c.went) == 0 {
			t.Errorf("out of it the wires were told %v, and the host is at %+v", c.went, f.h.shown)
		}
	})
}

// A wait that ran out is not begun again before the wires or the connection change.
func TestSettleOnce(t *testing.T) {
	w := newWired(t)
	silent := func() (part func()) {
		t.Helper()
		conn, far := w.pipe()
		over := make(chan struct{})
		go func() { defer close(over); w.h.Serve(conn) }()
		hello := make([]byte, headerSize+helloSize+headerSize+1)
		if _, err := io.ReadFull(far, hello); err != nil {
			t.Fatal(err)
		}
		return func() { far.Close(); <-over }
	}
	waits := func() <-chan struct{} {
		done := make(chan struct{})
		go func() { defer close(done); w.h.Settle(t.Context()) }()
		return done
	}
	ends := func(what string, done <-chan struct{}) {
		t.Helper()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Fatalf("%s did not end", what)
		}
	}
	for i := range 2 {
		part := silent()
		done := waits()
		w.clk.AwaitArms(t, settleBound, i+1)
		w.clk.Advance(settleBound)
		ends("a wait", done)
		for range 20 {
			w.h.Set(Computer{Power: On, Resets: uint64(i)})
			ends("a wait after one that ran out", waits())
		}
		if got := w.clk.Armed(settleBound); got != i+1 {
			t.Errorf("%d waits were begun on connection %d, want one", got-i, i+1)
		}
		part()
	}
	b := espitest.NewBus(7)
	w.join(b)
	w.settled(0)
	if !b.Up() {
		t.Error("the wait ended before the wires of a bus that works")
	}
}

// An emulator that speaks another version of the protocol is told of, once.
func TestAnotherVersion(t *testing.T) {
	w := newWired(t)
	for range 2 {
		conn, far := w.pipe()
		body := slices.Concat(hello{version: version + 1, id: 7}.frame().body, []byte{1, 2, 3, 4})
		if _, err := far.Write(frame{typeHello, body}.append(nil)); err != nil {
			t.Fatal(err)
		}
		w.h.Serve(conn) // which ends by itself
		far.Close()
	}
	if got := w.told(); strings.Contains(got, "\n") || !strings.Contains(got, "another version") {
		t.Errorf("the log says %q", got)
	}
}

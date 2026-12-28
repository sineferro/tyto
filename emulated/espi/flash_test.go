// SPDX-License-Identifier: BSD-3-Clause

package espi

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/sineferro/tyto/emulated/espi/espitest"
)

// chip is a flash in memory. It fails once broken, and a read or write of it begins with holds, where that is set.
type chip struct {
	mu     sync.Mutex
	b      []byte
	broken bool
	holds  func()
}

func (c *chip) ReadAt(p []byte, at int64) (int, error) {
	return c.do(p, at, func(b []byte) { copy(p, b) })
}

func (c *chip) WriteAt(p []byte, at int64) (int, error) {
	return c.do(p, at, func(b []byte) { copy(b, p) })
}

func (c *chip) do(p []byte, at int64, move func([]byte)) (int, error) {
	if c.holds != nil {
		c.holds()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.broken {
		return 0, errors.New("a chip that is broken")
	}
	if at < 0 || at+int64(len(p)) > int64(len(c.b)) {
		return 0, io.ErrUnexpectedEOF
	}
	move(c.b[at : at+int64(len(p))])
	return len(p), nil
}

func (c *chip) held() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return bytes.Clone(c.b)
}

const chipSize = 1 << 20

// numbered is a chip of chipSize whose bytes tell their place.
func numbered() *chip {
	c := &chip{b: make([]byte, chipSize)}
	for i := range c.b {
		c.b[i] = byte(i ^ i>>8 ^ i>>16)
	}
	return c
}

// flashAsk is a request's packet: its cycle, its tag, its length as it is on the bus, its address and its data.
func flashAsk(cycle, tag byte, length int, at uint32, data ...byte) []byte {
	b := binary.BigEndian.AppendUint32([]byte{cycle, tag<<4 | byte(length>>8), byte(length)}, at)
	return append(b, data...)
}

func flashFrame(number uint32, packet []byte) frame {
	b := binary.LittleEndian.AppendUint32(nil, number)
	return frame{typeFlash, append(append(b, 0, 0, 0, 0), packet...)}
}

func TestFlash(t *testing.T) {
	up := func(t *testing.T) (*wired, *espitest.Bus, *chip) {
		t.Helper()
		w, b, c := newWired(t), espitest.NewBus(7), numbered()
		w.h.cfg.Flash = &Flash{Chip: c, Size: chipSize}
		w.join(b)
		w.settled(0)
		return w, b, c
	}
	is := func(t *testing.T, what string, got, want []byte) {
		t.Helper()
		if !bytes.Equal(got, want) {
			t.Errorf("%s was completed by %d bytes, % x, want %d, % x", what, len(got), got[:min(len(got), 16)], len(want),
				want[:min(len(want), 16)])
		}
	}
	done, failed := []byte{0x06, 0x50, 0}, []byte{0x0c, 0x50, 0}
	t.Run("T-EMUC-201", func(t *testing.T) {
		t.Run("the channel is of the chipset's flash, with the most that the controller can do", func(t *testing.T) {
			_, b, _ := up(t)
			b.Await(t, "the channel", func() bool { return b.Register(0x40)&1 != 0 })
			if v := b.Register(0x40); v&0x7f1d != 0x7000|3<<8|3<<2|1 {
				t.Errorf("the flash channel is configured as %#x", v)
			}
		})
		t.Run("its payload is the controller's most, up to the bus's", func(t *testing.T) {
			for most, want := range map[uint32]uint32{1: 1, 2: 2, 3: 3, 4: 3, 7: 3} {
				v := binary.LittleEndian.Uint32(flashConfig(most << 5).body[2:])
				if got := v >> 8 & 7; got != want {
					t.Errorf("a controller of %d is given %d, want %d", most, got, want)
				}
			}
		})
		t.Run("a chipset without a flash leaves the channel off", func(t *testing.T) {
			w, b := newWired(t), espitest.NewBus(7)
			w.join(b)
			w.settled(0)
			b.Await(t, "the channels", func() bool { return b.Wires()[0x41] == 1 })
			if v := b.Register(0x40); v&1 != 0 {
				t.Errorf("the flash channel is configured as %#x", v)
			}
		})
		t.Run("a read has the bytes at its address in one completion", func(t *testing.T) {
			_, b, c := up(t)
			for _, n := range []int{1, 64, 300, 4096} {
				const at = 0x54321
				is(t, "a read", b.Access(t, flashAsk(0, 5, n&0xfff, at)),
					append([]byte{0x0f, 0x50 | byte(n>>8&0x0f), byte(n)}, c.held()[at:at+n]...))
			}
		})
		t.Run("a write clears bits and sets none", func(t *testing.T) {
			_, b, c := up(t)
			want := c.held()
			is(t, "a write", b.Access(t, flashAsk(1, 5, 4, 0x101fe, 0x0f, 0xf0, 0xff, 0)), done)
			for i, m := range []byte{0x0f, 0xf0, 0xff, 0} {
				want[0x101fe+i] &= m
			}
			if !bytes.Equal(c.held(), want) {
				t.Error("the chip is not as a write leaves it")
			}
		})
		t.Run("an erase sets every bit of the whole block that its address is in, and no other", func(t *testing.T) {
			for code, size := range map[int]int{1: 4 << 10, 2: 64 << 10, 4: 128 << 10, 5: 256 << 10} {
				_, b, c := up(t)
				want := c.held()
				is(t, "an erase", b.Access(t, flashAsk(2, 5, code, 0x80123)), done)
				copy(want[0x80000:], bytes.Repeat([]byte{0xff}, size))
				if !bytes.Equal(c.held(), want) {
					t.Errorf("the chip is not as an erase of %d leaves it", size)
				}
			}
		})
		t.Run("what is not on the chip fails, changes nothing, and the next request is served", func(t *testing.T) {
			w, b, c := up(t)
			was := c.held()
			for what, packet := range map[string][]byte{
				"a read over the end":          flashAsk(0, 5, 2, chipSize-1),
				"a read of the last address":   flashAsk(0, 5, 1, 0xffffffff),
				"a write over the end":         flashAsk(1, 5, 2, chipSize-1, 0, 0),
				"an erase after the end":       flashAsk(2, 5, 1, chipSize),
				"an erase by no code there is": flashAsk(2, 5, 3, 0),
			} {
				is(t, what, b.Access(t, packet), failed)
			}
			is(t, "a read up to the end", b.Access(t, flashAsk(0, 5, 1, chipSize-1)), []byte{0x0f, 0x50, 1, was[chipSize-1]})
			if !bytes.Equal(c.held(), was) || w.told() != "" {
				t.Errorf("the chip changed, or the log says %q", w.told())
			}
		})
		t.Run("a chip that cannot be read or written fails its requests, and is told of once", func(t *testing.T) {
			w, b, c := up(t)
			c.mu.Lock()
			c.broken = true
			c.mu.Unlock()
			for _, packet := range [][]byte{flashAsk(0, 5, 1, 0), flashAsk(1, 5, 1, 0, 0), flashAsk(2, 5, 1, 0)} {
				is(t, "a request", b.Access(t, packet), failed)
			}
			if got := w.told(); strings.Count(got, "\n") != 0 || !strings.Contains(got, "flash could not be read or written") {
				t.Errorf("the log says %q, want one line", got)
			}
		})
		t.Run("a request that the bus does not allow ends the connection", func(t *testing.T) {
			for what, packet := range map[string][]byte{
				"a completion":                flashAsk(0x0f, 0, 4, 0),
				"a read with data":            flashAsk(0, 0, 1, 0, 1),
				"an erase with data":          flashAsk(2, 0, 1, 0, 1),
				"a write without all its own": flashAsk(1, 0, 3, 0, 1, 2),
				"no address":                  {0x02, 0, 1},
			} {
				w, b, c := newWired(t), espitest.NewBus(7), numbered()
				w.h.cfg.Flash = &Flash{Chip: c, Size: chipSize}
				_, over := w.join(b)
				w.settled(0)
				was := c.held()
				b.Ask(packet)
				<-over
				if !bytes.Equal(c.held(), was) || !strings.Contains(w.told(), "broke the protocol") {
					t.Errorf("%s: the chip changed, or the log says %q", what, w.told())
				}
			}
		})
	})
	t.Run("T-EMUC-202", func(t *testing.T) {
		t.Run("the computer is set while the chip is slow, and the wires follow after it", func(t *testing.T) {
			w, b, c := up(t)
			entered, let := make(chan struct{}, 1), make(chan struct{})
			c.holds = func() { entered <- struct{}{}; <-let }
			b.Ask(flashAsk(0, 5, 1, 0))
			<-entered
			w.h.Set(Computer{Power: On}) // returns, though the chip has yet to
			close(let)
			w.settled(0)
			b.Await(t, "the computer on and the read complete", func() bool { return b.Up() && !b.Asking() })
		})
		t.Run("a request whose connection ends is completed on the next, and carried out once", func(t *testing.T) {
			w, b, c := newWired(t), espitest.NewBus(7), numbered()
			w.h.cfg.Flash = &Flash{Chip: c, Size: chipSize}
			ended, _ := w.join(b)
			w.settled(0)
			entered, let := make(chan struct{}, 2), make(chan struct{})
			c.holds = func() { entered <- struct{}{}; <-let }
			b.Ask(flashAsk(0, 5, 1, 9))
			<-entered
			b.Cut()
			close(let)
			ended()
			w.join(b)
			b.Await(t, "the completion", func() bool { return !b.Asking() })
			is(t, "the read", b.Done()[0], []byte{0x0f, 0x50, 1, 9})
			if len(entered) != 0 {
				t.Error("the chip was read twice for one request")
			}
		})
		// taken is a host that carried out one request, whose completion it has yet to send.
		taken := func(t *testing.T) *far {
			t.Helper()
			f := newFar(40)
			f.h.cfg.Flash = &Flash{Chip: numbered(), Size: chipSize}
			if _, _, err := f.connect(t, 7, 0, 0); err != nil {
				t.Fatal(err)
			}
			if err := f.h.take(flashFrame(1, flashAsk(0, 5, 1, 9))); err != nil || !f.h.access() {
				t.Fatal("the request was not carried out", err)
			}
			return f
		}
		// next requires that request number of the firmware's is the one that is completed.
		next := func(t *testing.T, f *far, number byte) {
			t.Helper()
			if o := of(f.step(t), typeFlash); len(o) != 0 {
				t.Errorf("a firmware that has asked nothing is told % x", o)
			}
			if err := f.h.take(flashFrame(uint32(number), flashAsk(0, 5, 1, 8))); err != nil {
				t.Fatal(err)
			}
			f.h.access()
			want := []byte{1, 0, 0, 0, number, 0, 0, 0, 0x0f, 0x50, 1, 8}
			if o := of(f.step(t), typeFlash); len(o) != 1 || !bytes.Equal(o[0], want) {
				t.Errorf("it is told % x, want % x", o, want)
			}
		}
		t.Run("a firmware that restarted is not told of what it asked before", func(t *testing.T) {
			f := taken(t)
			if err := f.h.take(upState(2)); err != nil {
				t.Fatal(err)
			}
			next(t, f, 2)
		})
		t.Run("nor is another controller", func(t *testing.T) {
			f := taken(t)
			f.h.end()
			if _, out, err := f.connect(t, 8, 0, 0); err != nil || len(of(out, typeFlash)) != 0 {
				t.Fatalf("it is told % x, %v", of(out, typeFlash), err)
			}
			next(t, f, 1)
		})
		t.Run("a completion is sent once, over a channel that is up, after the firmware took the one before", func(t *testing.T) {
			f := taken(t)
			down := upState(1)
			down.body[4*5] &^= byte(channelEnable)
			for _, s := range []struct {
				state frame
				want  int
			}{{down, 0}, {upState(1), 1}, {upState(1), 0}} {
				if err := f.h.take(s.state); err != nil {
					t.Fatal(err)
				}
				if o := of(f.step(t), typeFlash); len(o) != s.want {
					t.Fatalf("the host completes %d requests, want %d", len(o), s.want)
				}
			}
			if err := f.h.take(flashFrame(2, flashAsk(0, 5, 1, 8))); err != nil {
				t.Fatal(err)
			}
			f.h.access()
			if o := of(f.step(t), typeFlash); len(o) != 0 {
				t.Errorf("it is told % x before it took the last", o)
			}
			if err := f.h.take(frame{typeTaken, []byte{byte(flashChannel) + 2, 0, 1, 0, 0, 0}}); err != nil {
				t.Fatal(err)
			}
			if o := of(f.step(t), typeFlash); len(o) != 1 || o[0][4] != 2 {
				t.Errorf("it is told % x, want the completion of the second", o)
			}
			if err := f.h.take(frame{typeTaken, []byte{byte(flashChannel) + 2, 0, 2, 0, 0, 0}}); err != nil {
				t.Fatal(err)
			}
			if o := of(f.step(t), typeFlash); len(o) != 0 {
				t.Errorf("it is told % x again", o)
			}
		})
		t.Run("a chipset without a flash takes no request for one", func(t *testing.T) {
			f := newFar(40)
			if _, _, err := f.connect(t, 7, 0, 0); err != nil {
				t.Fatal(err)
			}
			if err := f.h.take(flashFrame(1, flashAsk(0, 5, 1, 9))); err == nil {
				t.Error("the request was taken")
			}
		})
	})
}

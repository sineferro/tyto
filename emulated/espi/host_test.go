// SPDX-License-Identifier: BSD-3-Clause

package espi

import (
	"bytes"
	"context"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/tyto/emulated/emutest"
	"github.com/sineferro/tyto/emulated/espi/espitest"
)

var epoch = time.Date(2031, 2, 9, 23, 4, 5, 0, time.UTC) // a Sunday

// wired is a host and the bus it is played on.
type wired struct {
	t    *testing.T
	h    *Host
	clk  *emutest.Spy
	path string
	ln   net.Listener

	mu      sync.Mutex
	celsius int
	reads   bool
	logs    []string
}

func newWired(t *testing.T) *wired {
	t.Helper()
	w := &wired{t: t, clk: emutest.NewSpy(epoch), path: filepath.Join(t.TempDir(), "s")}
	w.h = New(Config{Clock: w.clk, Now: w.clk.Now,
		Temperature: func() (int, bool) { w.mu.Lock(); defer w.mu.Unlock(); return w.celsius, w.reads },
		Log:         func(s string) { w.mu.Lock(); defer w.mu.Unlock(); w.logs = append(w.logs, s) }})
	ln, err := net.Listen("unix", w.path)
	if err != nil {
		t.Fatal(err)
	}
	w.ln = ln
	t.Cleanup(func() { ln.Close() })
	return w
}

// pipe is a connection of the host's and its far end.
func (w *wired) pipe() (conn, far net.Conn) {
	w.t.Helper()
	conn, err := net.Dial("unix", w.path)
	if err != nil {
		w.t.Fatal(err)
	}
	if far, err = w.ln.Accept(); err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() { conn.Close(); far.Close() })
	return conn, far
}

// join connects the host to b until the returned func is called, or b cuts it, which over tells.
func (w *wired) join(b *espitest.Bus) (part func(), over <-chan struct{}) {
	w.t.Helper()
	conn, far := w.pipe()
	ended, was := make(chan struct{}), b.Hellos()
	var gs sync.WaitGroup
	gs.Go(func() { b.Serve(w.t, far) })
	gs.Go(func() { defer close(ended); w.h.Serve(conn) })
	part = sync.OnceFunc(func() { conn.Close(); gs.Wait() })
	w.t.Cleanup(part)
	b.Await(w.t, "the host's hello", func() bool { return b.Hellos() > was })
	return part, ended
}

func (w *wired) told() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return strings.Join(w.logs, "\n")
}

// settled waits for the wires to show the computer as it was last set, letting each hold of a reset pass.
func (w *wired) settled(holds int) {
	w.t.Helper()
	if holds > 0 {
		w.clk.AwaitArms(w.t, resetHold, holds)
		w.clk.Advance(resetHold)
	}
	done := make(chan struct{})
	go func() { defer close(done); w.h.Settle(w.t.Context()) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		w.t.Fatal("the wires never settled")
	}
}

func edges(t *testing.T, b *espitest.Bus, want string) {
	t.Helper()
	all := strings.Fields(want)
	b.Await(t, want, func() bool { return len(b.Edges()) >= len(all) })
	if got := b.Edges(); !slices.Equal(got, all) {
		t.Errorf("the wires went\n%v, want\n%v", got, all)
	}
	b.Clear()
}

const (
	goesUp = "S5=1 S4=1 S3=1 SUS_STAT=1 PLTRST=1"
	cut    = "HOST_RST_WARN=1 SUS_STAT=0 PLTRST=0 S3=0 S4=0 S5=0"
)

func TestHost(t *testing.T) {
	t.Run("T-EMUC-192", func(t *testing.T) {
		t.Run("the wires follow the computer's power, its resets and its power cycles", func(t *testing.T) {
			w, b := newWired(t), espitest.NewBus(7)
			w.join(b)
			w.settled(0)
			edges(t, b, "SUS_WARN=1")
			if v := b.Register(0x20); v&1 == 0 || v>>16&0x3f != v>>8&0x3f {
				t.Errorf("the wires' channel is configured as %#x", v)
			}
			if v := b.Register(0x30); v&0x701 != 0x301 {
				t.Errorf("the OOB channel is configured as %#x", v)
			}
			w.h.Set(Computer{Power: Starting})
			w.settled(0)
			edges(t, b, "S5=1 S4=1 S3=1")
			w.h.Set(Computer{Power: On})
			w.settled(0)
			edges(t, b, "SUS_STAT=1 PLTRST=1")
			w.h.Set(Computer{Power: On, Resets: 1})
			w.settled(1)
			edges(t, b, "HOST_RST_WARN=1 PLTRST=0 PLTRST=1")
			w.h.Set(Computer{Power: On, Resets: 3, Cycles: 1})
			w.settled(2)
			edges(t, b, cut+" "+goesUp)
			w.h.Set(Computer{Power: Off, Resets: 4, Cycles: 1})
			w.settled(3)
			edges(t, b, cut)
			w.h.Set(Computer{Power: On, Resets: 4, Cycles: 1})
			w.settled(0)
			edges(t, b, goesUp)
		})
		t.Run("a computer that is turned off or cycled as it starts is in its reset already", func(t *testing.T) {
			w, b := newWired(t), espitest.NewBus(7)
			w.h.Set(Computer{Power: Starting})
			w.join(b)
			w.settled(0)
			edges(t, b, "S3=1 S4=1 S5=1 SUS_WARN=1")
			w.h.Set(Computer{Power: Off, Resets: 1})
			w.settled(0)
			edges(t, b, "S3=0 S4=0 S5=0")
			w.h.Set(Computer{Power: Starting, Resets: 1})
			w.settled(0)
			edges(t, b, "S5=1 S4=1 S3=1")
			w.h.Set(Computer{Power: Starting, Resets: 2, Cycles: 1})
			w.settled(0)
			edges(t, b, "S3=0 S4=0 S5=0 S5=1 S4=1 S3=1")
		})
		t.Run("a firmware that acknowledges nothing is waited for within a bound", func(t *testing.T) {
			w, b := newWired(t), espitest.NewBus(7)
			b.Deaf()
			w.h.Set(Computer{Power: On})
			w.join(b)
			w.settled(0)
			b.Clear()
			w.h.Set(Computer{Power: Off})
			b.Await(t, "a warning", func() bool { return len(b.Edges()) == 1 })
			w.clk.AwaitArms(t, stepBound, 2) // that of the computer coming out of its reset was the first
			edges(t, b, "HOST_RST_WARN=1")
			w.clk.Advance(stepBound)
			w.settled(1)
			edges(t, b, strings.TrimPrefix(cut, "HOST_RST_WARN=1 "))
		})
		t.Run("a firmware that is not ready for the wires is not warned", func(t *testing.T) {
			w, b := newWired(t), espitest.NewBus(7)
			b.Unready()
			w.h.Set(Computer{Power: On})
			w.join(b)
			w.settled(0)
			b.Clear()
			w.h.Set(Computer{Power: Off})
			w.settled(1)
			edges(t, b, strings.TrimPrefix(cut, "HOST_RST_WARN=1 "))
		})
	})
	t.Run("T-EMUC-193", func(t *testing.T) {
		t.Run("a connection tells the levels anew, and nothing that passed before it", func(t *testing.T) {
			w, b := newWired(t), espitest.NewBus(7)
			w.h.Set(Computer{Power: On})
			part, _ := w.join(b)
			w.settled(0)
			part()
			b.Clear()
			w.h.Set(Computer{Power: Off})
			w.h.Set(Computer{Power: On, Resets: 5, Cycles: 2})
			w.settled(0) // no one is connected: nothing waits
			part, _ = w.join(b)
			w.settled(0)
			edges(t, b, "")
			part()
			w.h.Set(Computer{Power: Off, Resets: 6, Cycles: 2})
			w.join(b)
			w.settled(1)
			edges(t, b, "SUS_STAT=0 PLTRST=0 S3=0 S4=0 S5=0")
		})
		t.Run("another controller in its place is told all", func(t *testing.T) {
			w := newWired(t)
			w.h.Set(Computer{Power: On})
			part, _ := w.join(espitest.NewBus(7))
			w.settled(0)
			part()
			b := espitest.NewBus(8)
			w.join(b)
			w.settled(0)
			edges(t, b, goesUp+" SUS_WARN=1")
		})
		t.Run("a firmware that restarts under a running computer finds the wires as they were", func(t *testing.T) {
			w, b := newWired(t), espitest.NewBus(7)
			w.h.Set(Computer{Power: On})
			w.join(b)
			w.settled(0)
			b.Clear()
			b.Restart()
			w.settled(0)
			w.h.Set(Computer{Power: On, Resets: 1})
			w.settled(1)
			edges(t, b, "HOST_RST_WARN=1 PLTRST=0 PLTRST=1")
		})
		t.Run("a message that breaks the protocol ends the connection, and the next one works", func(t *testing.T) {
			for name, raw := range map[string]struct {
				kind byte
				body []byte
			}{
				"an unknown type":         {'Z', []byte{0}},
				"a length no state has":   {'S', []byte{0}},
				"a second hello":          {'H', bytes.Repeat([]byte{1}, 28)},
				"an answer to no message": {'K', []byte{2, 0, 1, 0, 0, 0}},
				"a message out of turn":   {'O', []byte{9, 0, 0, 0, 0x21, 0, 3, 1, 2, 3}},
				"a packet of no length":   {'O', []byte{1, 0, 0, 0, 0x21, 0, 9, 1, 2, 3}},
			} {
				t.Run(name, func(t *testing.T) {
					w, b := newWired(t), espitest.NewBus(7)
					_, over := w.join(b)
					w.settled(0)
					b.Raw(raw.kind, raw.body)
					select {
					case <-over:
					case <-time.After(30 * time.Second):
						t.Fatal("the connection never ended")
					}
					if !strings.Contains(w.told(), "broke the protocol") {
						t.Errorf("the log says %q", w.told())
					}
					w.join(b)
					w.settled(0)
				})
			}
		})
		t.Run("a request of the host's waits for the reset's end, no longer than its bound", func(t *testing.T) {
			w, b := newWired(t), espitest.NewBus(7)
			w.join(b)
			w.settled(0)
			w.h.Set(Computer{Power: On})
			w.settled(0)
			w.h.Set(Computer{Power: On, Resets: 1})
			done := make(chan struct{})
			go func() { defer close(done); w.h.Settle(t.Context()) }()
			w.clk.AwaitArms(t, resetHold, 1)
			select {
			case <-done:
				t.Fatal("it went on with the computer in its reset")
			default:
			}
			w.clk.Advance(resetHold)
			<-done
			if !b.Up() {
				t.Error("it went on before the computer was out of its reset")
			}
			b.Deaf()
			w.h.Set(Computer{Power: Off})
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			w.h.Settle(ctx) // returns, as its context has ended
		})
	})
}

func TestOOB(t *testing.T) {
	ask := func(command byte) []byte { return []byte{0x21, 0x50, 4, 0x02, command, 1, 0x0f} }
	up := func(t *testing.T) (*wired, *espitest.Bus) {
		t.Helper()
		w, b := newWired(t), espitest.NewBus(7)
		w.join(b)
		w.settled(0)
		return w, b
	}
	// answered is the last of n answers, once they are there.
	answered := func(t *testing.T, b *espitest.Bus, n int) []byte {
		t.Helper()
		b.Await(t, "an answer", func() bool { return len(b.Answers()) >= n })
		return b.Answers()[n-1]
	}
	t.Run("T-EMUC-194", func(t *testing.T) {
		t.Run("the chipset's temperature is the machine's as it is asked for", func(t *testing.T) {
			w, b := up(t)
			for i, c := range []struct {
				celsius int
				reads   bool
				want    byte
			}{{47, true, 47}, {52, true, 52}, {52, false, 0xff}, {-3, true, 0}, {300, true, 127}} {
				w.mu.Lock()
				w.celsius, w.reads = c.celsius, c.reads
				w.mu.Unlock()
				b.Send(t, ask(1))
				if got, want := answered(t, b, i+1), []byte{0x21, 0x50, 5, 0x0e, 1, 2, 3, c.want}; !bytes.Equal(got, want) {
					t.Errorf("of %+v the chipset answered % x, want % x", c, got, want)
				}
			}
		})
		t.Run("the chipset's clock is the computer's", func(t *testing.T) {
			_, b := up(t)
			b.Send(t, ask(2))
			want := []byte{0x21, 0x50, 12, 0x0e, 2, 9, 3, 2, 0x05, 0x04, 0x23, 1, 0x09, 0x02, 0x31}
			if got := answered(t, b, 1); !bytes.Equal(got, want) {
				t.Errorf("the chipset answered % x, want % x", got, want)
			}
		})
		t.Run("what a chipset does not know is taken and gets no answer", func(t *testing.T) {
			w, b := up(t)
			for _, packet := range [][]byte{ask(9), {0x21, 0, 4, 0x20, 1, 1, 0x0f},
				{0x21, 0, 5, 0x02, 1, 2, 0x0f, 0}, {0x21, 0, 3, 2, 1, 0},
				{0x22, 0, 4, 2, 1, 1, 0x0f}} {
				b.Send(t, packet)
			}
			b.Send(t, ask(1))
			answered(t, b, 1)
			if n := len(b.Answers()); n != 1 {
				t.Errorf("%d answers, want the one to what it knows", n)
			}
			if got := w.told(); strings.Count(got, "\n") != 0 || !strings.Contains(got, "does not know") {
				t.Errorf("the log says %q, want one line", got)
			}
		})
		t.Run("an answer waits for a firmware that has yet to be ready", func(t *testing.T) {
			w, b := newWired(t), espitest.NewBus(7)
			b.Unready()
			w.join(b)
			w.settled(0)
			b.Send(t, ask(1))
			b.Await(t, "the request taken", func() bool { return !b.Waiting() })
			if n := len(b.Answers()); n != 0 {
				t.Fatalf("%d answers to a firmware that is not ready", n)
			}
			b.Ready()
			answered(t, b, 1)
		})
	})
}

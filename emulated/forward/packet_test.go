// SPDX-License-Identifier: BSD-3-Clause

package forward

import (
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
)

// firmware is a UDP socket that answers each datagram it gets with "re:" and its text, but for unheard, and tells each it got.
type firmware struct {
	pc  *net.UDPConn
	got chan []byte
}

func newFirmware(t *testing.T) *firmware {
	t.Helper()
	pc, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	f := &firmware{pc: pc, got: make(chan []byte, 4*maxWaiting)}
	go func() {
		buf := make([]byte, 2048)
		for {
			n, from, err := pc.ReadFromUDPAddrPort(buf)
			if err != nil {
				return
			}
			f.got <- append([]byte(nil), buf[:n]...)
			if string(buf[:n]) == unheard {
				continue
			}
			_, _ = pc.WriteToUDPAddrPort(append([]byte("re:"), buf[:n]...), from)
		}
	}()
	return f
}

func (f *firmware) at() *net.UDPAddr { return f.pc.LocalAddr().(*net.UDPAddr) }

func recv(t *testing.T, ch <-chan []byte) []byte {
	t.Helper()
	select {
	case b := <-ch:
		return b
	case <-time.After(failsafe):
		t.Fatal("nothing came")
		return nil
	}
}

// unheard is a datagram the firmware takes and never answers.
const unheard = "unheard"

var (
	one = netip.MustParseAddrPort("192.0.2.1:5000")
	two = netip.MustParseAddrPort("192.0.2.2:5000")
)

func TestFlows(t *testing.T) {
	t.Run("an answer goes back to the client that asked and to no other", func(t *testing.T) {
		fw := newFirmware(t)
		f := NewFlows(clock.Real(), fw.at, 8, time.Minute, 1024)
		defer f.Close()
		r1, r2 := make(chan []byte, 4), make(chan []byte, 4)
		if !f.Forward(one, []byte("a"), func(b []byte) { r1 <- append([]byte(nil), b...) }) ||
			!f.Forward(two, []byte("b"), func(b []byte) { r2 <- append([]byte(nil), b...) }) {
			t.Fatal("a datagram was not carried")
		}
		if string(recv(t, r1)) != "re:a" || string(recv(t, r2)) != "re:b" {
			t.Error("an answer went to the wrong client")
		}
		if f.Len() != 2 {
			t.Errorf("%d flows for two clients", f.Len())
		}
	})
	t.Run("each answer leaves as the oldest datagram not yet answered says, and a lost one is not given", func(t *testing.T) {
		fw := newFirmware(t)
		f := NewFlows(clock.Real(), fw.at, 8, time.Minute, 1024)
		defer f.Close()
		got := make(chan []byte, 4)
		f.Forward(one, []byte("a"), nil)
		f.Forward(one, []byte("b"), func(b []byte) { got <- append([]byte(nil), b...) })
		if string(recv(t, got)) != "re:b" || f.Len() != 1 {
			t.Errorf("the answer of the lost datagram was given, or a second flow was opened (%d)", f.Len())
		}
		select {
		case b := <-got:
			t.Errorf("a second answer %q was given", b)
		default:
		}
	})
	t.Run("what the firmware sends unasked goes back to the client of the flow", func(t *testing.T) {
		fw := newFirmware(t)
		f := NewFlows(clock.Real(), fw.at, 8, time.Minute, 1024)
		defer f.Close()
		first, last, other := make(chan []byte, 4), make(chan []byte, 4), make(chan []byte, 4)
		f.Forward(two, []byte("z"), func(b []byte) { other <- append([]byte(nil), b...) })
		recv(t, other)
		f.Forward(one, []byte("a"), func(b []byte) { first <- append([]byte(nil), b...) })
		recv(t, first)
		f.Forward(one, []byte("b"), func(b []byte) { last <- append([]byte(nil), b...) })
		recv(t, last)
		f.mu.Lock()
		client := f.flows[one].conn.LocalAddr().(*net.UDPAddr)
		f.mu.Unlock()
		for _, text := range []string{"console 1", "console 2"} {
			if _, err := fw.pc.WriteToUDP([]byte(text), client); err != nil {
				t.Fatal(err)
			}
			if b := recv(t, last); string(b) != text {
				t.Errorf("the client was given %q for %q", b, text)
			}
		}
		// A datagram whose answer is lost loses that answer alone.
		f.Forward(one, []byte("c"), nil)
		f.Forward(one, []byte("d"), func(b []byte) { last <- append([]byte(nil), b...) })
		if b := recv(t, last); string(b) != "re:d" {
			t.Errorf("after a lost answer the client was given %q", b)
		}
		if len(first) != 0 || len(other) != 0 {
			t.Error("what came unasked went another way too")
		}
	})
	t.Run("a datagram past the size is not carried", func(t *testing.T) {
		fw := newFirmware(t)
		f := NewFlows(clock.Real(), fw.at, 8, time.Minute, 4)
		defer f.Close()
		if f.Forward(one, []byte("12345"), func([]byte) {}) {
			t.Error("a datagram of five bytes was carried at size four")
		}
		if f.Len() != 0 {
			t.Error("a flow was opened for it")
		}
		if !f.Forward(one, []byte("1234"), func([]byte) {}) {
			t.Error("a datagram of the size was not carried")
		}
		if string(recv(t, fw.got)) != "1234" {
			t.Error("the firmware did not get exactly the datagram")
		}
	})
	t.Run("an answer past the size is not given", func(t *testing.T) {
		fw := newFirmware(t)
		f := NewFlows(clock.Real(), fw.at, 8, time.Minute, 4)
		defer f.Close()
		big, small := make(chan []byte, 1), make(chan []byte, 1)
		f.Forward(one, []byte("1234"), func(b []byte) { big <- append([]byte(nil), b...) })
		f.Forward(one, []byte("a"), func(b []byte) { small <- append([]byte(nil), b...) })
		if got := recv(t, small); string(got) != "re:a" {
			t.Errorf("the answer that fits is %q", got)
		}
		select {
		case b := <-big:
			t.Errorf("an answer of %d bytes was given at size four", len(b))
		default:
		}
	})
	t.Run("a flow remembers at most so many datagrams unanswered", func(t *testing.T) {
		fw := newFirmware(t)
		f := NewFlows(clock.NewDriven(epoch), fw.at, 8, time.Minute, 1024)
		defer f.Close()
		for range maxWaiting + 8 {
			f.Forward(one, []byte(unheard), nil)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if n := len(f.flows[one].waiting); n != maxWaiting {
			t.Errorf("the flow remembers %d", n)
		}
	})
	t.Run("what waited unanswered a second takes no later answer, and what waited less does", func(t *testing.T) {
		fw := newFirmware(t)
		clk := clock.NewDriven(epoch)
		f := NewFlows(clk, fw.at, 8, time.Hour, 1024)
		defer f.Close()
		stale, got := make(chan []byte, 4), make(chan []byte, 4)
		f.Forward(one, []byte(unheard), func(b []byte) { stale <- append([]byte(nil), b...) })
		recv(t, fw.got)
		clk.Advance(unanswered)
		f.Forward(one, []byte("lost"), nil)
		f.Forward(one, []byte("b"), func(b []byte) { got <- append([]byte(nil), b...) })
		if b := recv(t, got); string(b) != "re:b" {
			t.Errorf("the answer of b went to b as %q", b)
		}
		f.Forward(one, []byte(unheard), func(b []byte) { stale <- append([]byte(nil), b...) })
		recv(t, fw.got)
		clk.Advance(unanswered - time.Millisecond)
		f.Forward(one, []byte("c"), func(b []byte) { got <- append([]byte(nil), b...) })
		if b := recv(t, stale); string(b) != "re:c" {
			t.Errorf("within the second the answer of c went to what waited as %q", b)
		}
	})
	t.Run("a flow that has been quiet for the idle time ends, and one that has not goes on", func(t *testing.T) {
		fw := newFirmware(t)
		clk := clock.NewDriven(epoch)
		f := NewFlows(clk, fw.at, 8, time.Minute, 1024)
		defer f.Close()
		got := make(chan []byte, 8)
		f.Forward(one, []byte("a"), func(b []byte) { got <- b })
		recv(t, got)
		clk.Advance(40 * time.Second)
		f.Forward(two, []byte("b"), func(b []byte) { got <- b })
		recv(t, got)
		if err := clk.BlockUntil(1, failsafe); err != nil {
			t.Fatal(err)
		}
		clk.Advance(30 * time.Second) // one has been quiet 70 s, two 30 s
		if err := clk.BlockUntil(1, failsafe); err != nil {
			t.Fatal(err)
		}
		if f.Len() != 1 {
			t.Errorf("%d flows after the idle time of one", f.Len())
		}
		clk.Advance(time.Minute)
		if f.Len() != 0 || clk.Waiters() != 0 {
			t.Errorf("%d flows and %d timers left once every flow was quiet", f.Len(), clk.Waiters())
		}
	})
	t.Run("a full table lets the flow quiet longest give way", func(t *testing.T) {
		fw := newFirmware(t)
		clk := clock.NewDriven(epoch)
		f := NewFlows(clk, fw.at, 2, time.Hour, 1024)
		defer f.Close()
		got := make(chan []byte, 8)
		reply := func(b []byte) { got <- b }
		f.Forward(one, []byte("a"), reply)
		recv(t, got)
		clk.Advance(time.Second)
		f.Forward(two, []byte("b"), reply)
		recv(t, got)
		clk.Advance(time.Second)
		f.Forward(netip.MustParseAddrPort("192.0.2.3:1"), []byte("c"), reply)
		recv(t, got)
		if f.Len() != 2 {
			t.Fatalf("%d flows in a table of two", f.Len())
		}
		f.Forward(two, []byte("d"), reply) // two stayed: had one stayed, it would be a new flow and this would evict
		if string(recv(t, got)) != "re:d" || f.Len() != 2 {
			t.Error("the flow that was not the quietest was lost")
		}
	})
	t.Run("a drop ends every flow, and Close carries no more and leaves no goroutine", func(t *testing.T) {
		fw := newFirmware(t)
		f := NewFlows(clock.Real(), fw.at, 8, time.Minute, 1024)
		f.Forward(one, []byte("a"), func([]byte) {})
		f.Drop()
		if f.Len() != 0 {
			t.Error("a flow survived a drop")
		}
		if !f.Forward(one, []byte("a"), func([]byte) {}) {
			t.Error("a datagram after a drop was not carried")
		}
		f.Close()
		if f.Forward(one, []byte("a"), func([]byte) {}) || f.Len() != 0 {
			t.Error("a datagram was carried after Close")
		}
	})
	t.Run("a flow opened after the firmware's address moved goes to where it is now", func(t *testing.T) {
		before, after := newFirmware(t), newFirmware(t)
		at := before.at()
		f := NewFlows(clock.Real(), func() *net.UDPAddr { return at }, 8, time.Minute, 1024)
		defer f.Close()
		f.Forward(one, []byte("a"), func([]byte) {})
		recv(t, before.got)
		f.Drop()
		at = after.at()
		f.Forward(one, []byte("b"), func([]byte) {})
		if string(recv(t, after.got)) != "b" {
			t.Error("the flow went elsewhere")
		}
	})
}

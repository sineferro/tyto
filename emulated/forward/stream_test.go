// SPDX-License-Identifier: BSD-3-Clause

package forward

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
)

const failsafe = 30 * time.Second

var epoch = time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)

// pair is two ends of one TCP connection on the loopback.
func pair(t *testing.T) (a, b *net.TCPConn) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := make(chan net.Conn, 1)
	go func() { c, _ := ln.Accept(); got <- c }()
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	s := <-got
	t.Cleanup(func() { c.Close(); s.Close() })
	return c.(*net.TCPConn), s.(*net.TCPConn)
}

// spliced runs Splice between a client and a firmware that the test plays: its two ends, and a channel closed once Splice
// has returned.
type spliced struct {
	client, firmware *net.TCPConn
	done             chan struct{}
}

func splice(t *testing.T, clk clock.Clock, half time.Duration) *spliced {
	t.Helper()
	cl, relayed := pair(t)
	up, fw := pair(t)
	s := &spliced{client: cl, firmware: fw, done: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		defer close(s.done)
		Splice(ctx, clk, relayed, func(context.Context) (net.Conn, error) { return up, nil }, half)
	}()
	return s
}

func (s *spliced) ended(t *testing.T) {
	t.Helper()
	select {
	case <-s.done:
	case <-time.After(failsafe):
		t.Fatal("Splice did not return")
	}
}

// told is a driven clock that tells of each timer armed or stopped, and knows when the last was armed.
type told struct {
	*clock.Driven
	moved chan struct{} // holds one word, that a timer was armed or stopped

	mu    sync.Mutex // held over each arm and advance, so that armed is the time that the timer took
	armed time.Time
}

type toldTimer struct {
	clock.Timer
	c *told
}

func (c *told) tell() {
	select {
	case c.moved <- struct{}{}:
	default:
	}
}

func (c *told) AfterFunc(d time.Duration, f func()) clock.Timer {
	defer c.tell()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.armed = c.Now()
	return toldTimer{c.Driven.AfterFunc(d, f), c}
}

func (t toldTimer) Stop() bool {
	defer t.c.tell()
	return t.Timer.Stop()
}

func (c *told) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Driven.Advance(d)
}

// writes says whether a write has begun since the clock was last advanced.
func (c *told) writes() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.armed.Equal(c.Now())
}

func (c *told) until(t *testing.T, what string, so func() bool) {
	t.Helper()
	bound := time.After(failsafe)
	for !so() {
		select {
		case <-c.moved:
		case <-bound:
			t.Fatal(what)
		}
	}
}

func TestSplice(t *testing.T) {
	t.Run("what each side sends reaches the other whole and in order, large bodies too", func(t *testing.T) {
		s := splice(t, clock.Real(), time.Minute)
		up, down := bytes.Repeat([]byte("abcdefg"), 150_000), bytes.Repeat([]byte("0123456789"), 130_000)
		var wg sync.WaitGroup
		got := func(from io.Reader, want []byte, what string) {
			defer wg.Done()
			b := make([]byte, len(want))
			if _, err := io.ReadFull(from, b); err != nil || !bytes.Equal(b, want) {
				t.Errorf("%s: read %v, bytes equal %v", what, err, bytes.Equal(b, want))
			}
		}
		wg.Add(2)
		go got(s.firmware, up, "to the firmware")
		go got(s.client, down, "to the client")
		go func() { _, _ = s.client.Write(up) }()
		go func() { _, _ = s.firmware.Write(down) }()
		wg.Wait()
	})
	t.Run("a byte is carried on at once, with no more to come", func(t *testing.T) {
		s := splice(t, clock.Real(), time.Minute)
		if _, err := s.client.Write([]byte{7}); err != nil {
			t.Fatal(err)
		}
		b := make([]byte, 1)
		if _, err := io.ReadFull(s.firmware, b); err != nil || b[0] != 7 {
			t.Fatalf("read %v %v", b, err)
		}
	})
	t.Run("a side that ends cleanly leaves the other its way back, and the end is carried on", func(t *testing.T) {
		s := splice(t, clock.Real(), time.Minute)
		_ = s.client.CloseWrite()
		if b, err := io.ReadAll(s.firmware); err != nil || len(b) != 0 {
			t.Fatalf("the firmware read %q, %v", b, err)
		}
		if _, err := s.firmware.Write([]byte("late answer")); err != nil {
			t.Fatal(err)
		}
		_ = s.firmware.Close()
		if b, err := io.ReadAll(s.client); err != nil || string(b) != "late answer" {
			t.Fatalf("the client read %q, %v", b, err)
		}
		s.ended(t)
	})
	t.Run("a side that ends and leaves the other open is closed at the half-open bound", func(t *testing.T) {
		clk := clock.NewDriven(epoch)
		s := splice(t, clk, time.Minute)
		_ = s.client.CloseWrite()
		if err := clk.BlockUntil(1, failsafe); err != nil {
			t.Fatal(err)
		}
		clk.Advance(59 * time.Second)
		select {
		case <-s.done:
			t.Fatal("Splice returned before the bound")
		default:
		}
		clk.Advance(time.Second)
		s.ended(t)
		if _, err := s.client.Read(make([]byte, 1)); err == nil || err == io.EOF {
			t.Errorf("the client read %v, not a reset", err)
		}
	})
	for _, side := range []string{"firmware", "client"} {
		t.Run("a "+side+" that takes nothing of what it is sent for the half-open bound resets both", func(t *testing.T) {
			clk := clock.NewDriven(epoch)
			sender, sent := pair(t)
			stuck, hung := net.Pipe() // a write to stuck waits until hung reads, which it never does
			t.Cleanup(func() { hung.Close() })
			client, up := net.Conn(sent), stuck
			if side == "client" {
				client, up = stuck, sent
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				Splice(context.Background(), clk, client, func(context.Context) (net.Conn, error) { return up, nil }, time.Minute)
			}()
			if _, err := sender.Write([]byte("a body")); err != nil {
				t.Fatal(err)
			}
			if err := clk.BlockUntil(1, failsafe); err != nil {
				t.Fatal(err)
			}
			clk.Advance(59 * time.Second)
			select {
			case <-done:
				t.Fatal("Splice returned before the bound")
			default:
			}
			clk.Advance(time.Second)
			select {
			case <-done:
			case <-time.After(failsafe):
				t.Fatal("Splice did not return")
			}
			if _, err := sender.Read(make([]byte, 1)); err == nil || err == io.EOF {
				t.Errorf("the other side read %v, not a reset", err)
			}
		})
	}
	t.Run("a client that reads slowly has the whole of a long answer, and one that is only quiet stays", func(t *testing.T) {
		clk := &told{Driven: clock.NewDriven(epoch), moved: make(chan struct{}, 1)}
		s := splice(t, clk, time.Minute)
		_ = s.client.SetReadBuffer(64 << 10)
		const step, steps = 256 << 10, 40
		go func() { _, _ = s.firmware.Write(make([]byte, step*steps)) }()
		b := make([]byte, step)
		for i := range steps {
			if _, err := io.ReadFull(s.client, b); err != nil {
				t.Fatalf("after %d reads, 50 seconds apart: %v", i, err)
			}
			if i < steps-10 { // while more is left than the two sockets hold
				clk.until(t, "no write followed what the client read", clk.writes)
				clk.Advance(50 * time.Second)
			}
		}
		clk.until(t, "the last write did not end", func() bool { return clk.Waiters() == 0 })
		clk.Advance(time.Hour)
		if _, err := s.firmware.Write([]byte{7}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadFull(s.client, b[:1]); err != nil || b[0] != 7 {
			t.Errorf("after an hour with nothing sent the client read %v, %v", b[0], err)
		}
	})
	t.Run("a way that fails resets both", func(t *testing.T) {
		s := splice(t, clock.Real(), time.Minute)
		_ = s.firmware.SetLinger(0)
		_ = s.firmware.Close()
		s.ended(t)
		if _, err := io.ReadAll(s.client); err == nil {
			t.Error("the client was ended cleanly, not reset")
		}
	})
	t.Run("a context that ends closes both", func(t *testing.T) {
		cl, relayed := pair(t)
		up, fw := pair(t)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			Splice(ctx, clock.Real(), relayed, func(context.Context) (net.Conn, error) { return up, nil }, time.Minute)
		}()
		cancel()
		<-done
		for _, c := range []net.Conn{cl, fw} {
			if _, err := c.Read(make([]byte, 1)); err == nil {
				t.Error("a side was left open")
			}
		}
	})
	t.Run("a firmware that cannot be reached resets the client", func(t *testing.T) {
		cl, relayed := pair(t)
		unreachable := func(context.Context) (net.Conn, error) { return nil, errors.New("x") }
		Splice(context.Background(), clock.Real(), relayed, unreachable, time.Minute)
		if _, err := cl.Read(make([]byte, 1)); err == nil || err == io.EOF {
			t.Errorf("the client read %v, not a reset", err)
		}
	})
}

func TestTable(t *testing.T) {
	t.Run("it holds no more than its cap, and a place is free again once its hold is done", func(t *testing.T) {
		tb := NewTable(2)
		a, _ := pair(t)
		b, _ := pair(t)
		c, _ := pair(t)
		doneA, ok := tb.Add(a)
		_, ok2 := tb.Add(b)
		if !ok || !ok2 {
			t.Fatal("a table of two refused one of two")
		}
		if _, ok := tb.Add(c); ok {
			t.Fatal("a table of two took a third")
		}
		doneA()
		doneA() // twice is once
		if _, ok := tb.Add(c); !ok || tb.Len() != 2 {
			t.Errorf("a freed place was not taken: %d held", tb.Len())
		}
	})
	t.Run("a reset resets what is held and takes more after", func(t *testing.T) {
		tb := NewTable(4)
		a, peer := pair(t)
		_, _ = tb.Add(a)
		tb.Reset()
		if _, err := peer.Read(make([]byte, 1)); err == nil || err == io.EOF {
			t.Errorf("the peer read %v, not a reset", err)
		}
		b, _ := pair(t)
		if _, ok := tb.Add(b); !ok {
			t.Error("the table took no connection after a reset")
		}
	})
	t.Run("a close resets, takes no more, and waits for every hold to be done", func(t *testing.T) {
		tb := NewTable(4)
		a, peer := pair(t)
		done, _ := tb.Add(a)
		closed := make(chan struct{})
		go func() { tb.Close(); close(closed) }()
		if _, err := peer.Read(make([]byte, 1)); err == nil || err == io.EOF {
			t.Errorf("the peer read %v, not a reset", err)
		}
		select {
		case <-closed:
			t.Fatal("Close returned with a hold left")
		default:
		}
		done()
		select {
		case <-closed:
		case <-time.After(failsafe):
			t.Fatal("Close did not return")
		}
		b, _ := pair(t)
		if _, ok := tb.Add(b); ok {
			t.Error("a closed table took a connection")
		}
	})
}

// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"bufio"
	"crypto/tls"
	"errors"
	"net"
	"os"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/testing/hooks"
)

// failAccepts has the run's accepts fail with err, n times.
func failAccepts(t *testing.T, n int64, err error) {
	t.Helper()
	var calls atomic.Int64
	hooks.OnRecordAccept(func() error {
		if calls.Add(1) <= n {
			return &net.OpError{Op: "accept", Net: "tcp", Err: err}
		}
		return nil
	})
	t.Cleanup(func() { hooks.OnRecordAccept(nil) })
}

// pacedAccepts has the run's first n accepts fail with err, and holds each of those and the next, which goes on to
// accept, until the test takes its number: so the run arms no pause of its own while the test advances its clock.
func pacedAccepts(t *testing.T, n int64, err error) <-chan int64 {
	t.Helper()
	var calls atomic.Int64
	taken, done := make(chan int64), make(chan struct{})
	hooks.OnRecordAccept(func() error {
		c := calls.Add(1)
		if c > n+1 {
			return nil
		}
		select {
		case taken <- c:
		case <-done:
		}
		if c <= n {
			return &net.OpError{Op: "accept", Net: "tcp", Err: err}
		}
		return nil
	})
	t.Cleanup(func() {
		close(done)
		hooks.OnRecordAccept(nil)
	})
	return taken
}

func TestAccept(t *testing.T) {
	t.Run("descriptors running out pause accepting on the run's clock, at most a second, then it goes on", func(t *testing.T) {
		for _, errno := range []syscall.Errno{syscall.EMFILE, syscall.ENFILE} {
			// The pauses double from 5ms and are held at a second from the ninth on.
			const fails = 10
			accepts := pacedAccepts(t, fails, os.NewSyscallError("accept", errno))
			r := newRig(t, script(), nil)
			next := func() {
				t.Helper()
				select {
				case <-accepts:
				case <-time.After(failsafe):
					t.Fatalf("%v: the run did not accept again", errno)
				}
			}
			for i := range fails {
				next()
				if err := r.clk.BlockUntil(1, failsafe); err != nil {
					t.Fatalf("%v: the run did not wait on its clock: %v", errno, err)
				}
				pause := min(5*time.Millisecond<<i, time.Second)
				r.clk.Advance(pause - time.Nanosecond)
				if r.clk.Waiters() != 1 {
					t.Fatalf("%v: pause %d ended before %v", errno, i+1, pause)
				}
				r.clk.Advance(time.Nanosecond)
				if r.clk.Waiters() != 0 {
					t.Fatalf("%v: pause %d went on past %v", errno, i+1, pause)
				}
			}
			next()
			okExchange(t, r, get("/redfish/v1/", r.run.Addr()))
			r.finish()
		}
	})
	t.Run("any other accept failure ends the run with exit 5", func(t *testing.T) {
		failAccepts(t, 1, errors.New("the listener broke"))
		r := newRig(t, script(), nil)
		e, ok := r.wait()
		if !ok {
			t.Fatal("the run went on after its listener failed")
		}
		var xe *exit.Error
		if e.code != 5 || !errors.As(e.err, &xe) || xe.Kind != exit.Internal {
			t.Errorf("the run ended %d (%v), want 5", e.code, e.err)
		}
	})
}

func TestTurnedAway(t *testing.T) {
	t.Run("a connection past the cap is closed and refused its handshake, however long the run takes to turn it away",
		func(t *testing.T) {
			defer limitConns(t, 2)()
			r := newRig(t, script(), nil)
			dialled := make(chan struct{})
			var taken atomic.Int64
			hooks.OnRecordTakeOn(func() {
				if taken.Add(1) > 2 {
					<-dialled
				}
			})
			t.Cleanup(func() { hooks.OnRecordTakeOn(nil) })
			for range 2 {
				frameOne(t, bufio.NewReader(r.sent(keptGet("/redfish/v1/", r.run.Addr()))), "GET")
			}
			c, err := tls.DialWithDialer(&net.Dialer{Timeout: failsafe}, "tcp", r.run.Addr(), r.clientTLS())
			close(dialled)
			var timeout net.Error
			switch {
			case err == nil:
				r.track(c)
				t.Error("a connection past the cap finished its handshake")
			case errors.As(err, &timeout) && timeout.Timeout():
				t.Errorf("a connection past the cap was left open: %v", err)
			}
			if tr, e := r.stop(); len(tr.Lines) != 2 || e.code != 10 {
				t.Errorf("%d lines, the run ended %d (%v); want the two served, and 10 for the one turned away",
					len(tr.Lines), e.code, e.err)
			}
		})
}

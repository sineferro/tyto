// SPDX-License-Identifier: BSD-3-Clause

//go:build unix

package dirlock_test

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/tyto/internal/dirlock"
)

// heldElsewhere takes a lock on dir, exclusive or shared, through a description of its own, as another process would.
func heldElsewhere(t *testing.T, dir string, exclusive bool) *os.File {
	t.Helper()
	f, err := dirlock.Lock(clock.Real(), dir, exclusive)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

// counted is a driven clock that tells when a timer is first armed on it, so a test sees a wait however brief.
type counted struct {
	*clock.Driven
	once  sync.Once
	armed chan struct{}
}

func onClock() *counted {
	return &counted{Driven: clock.NewDriven(time.Unix(0, 0)), armed: make(chan struct{})}
}

func (c *counted) NewTimer(dt time.Duration) clock.Timer {
	tm := c.Driven.NewTimer(dt)
	c.once.Do(func() { close(c.armed) })
	return tm
}

// asked runs Lock on dir as another goroutine, on the clock clk, and hands back what it returns.
func asked(clk clock.Clock, dir string, exclusive bool) <-chan error {
	got := make(chan error, 1)
	go func() {
		f, err := dirlock.Lock(clk, dir, exclusive)
		if f != nil {
			f.Close()
		}
		got <- err
	}()
	return got
}

// waiting returns once Lock waits on c, its deadline and its next try both armed, failing if it never does.
func waiting(t *testing.T, c *counted) {
	t.Helper()
	if err := c.BlockUntil(2, time.Minute); err != nil {
		t.Fatal(err)
	}
}

func TestLock(t *testing.T) {
	const patience = time.Second
	for _, c := range []struct {
		name      string
		held, ask *bool
	}{
		{"an exclusive lock no one holds", nil, new(true)},
		{"a shared lock no one holds", nil, new(false)},
		{"a shared lock beside another", new(false), new(false)},
	} {
		t.Run(c.name+" is taken without a wait", func(t *testing.T) {
			dir := t.TempDir()
			if c.held != nil {
				heldElsewhere(t, dir, *c.held)
			}
			clk := onClock()
			select {
			case err := <-asked(clk, dir, *c.ask):
				if err != nil {
					t.Fatalf("an unheld lock was refused: %v", err)
				}
			case <-clk.armed:
				t.Fatal("an unheld lock was waited on")
			}
			select {
			case <-clk.armed:
				t.Error("an unheld lock armed a timer")
			default:
			}
		})
	}
	for _, c := range []struct{ held, ask bool }{{true, false}, {true, true}, {false, true}} {
		t.Run(fmt.Sprintf("exclusive %v behind exclusive %v: a lock let go of while it waits is taken", c.ask, c.held),
			func(t *testing.T) {
				dir := t.TempDir()
				other := heldElsewhere(t, dir, c.held)
				clk := onClock()
				got := asked(clk, dir, c.ask)
				waiting(t, clk)
				other.Close()
				clk.Advance(patience / 2)
				if err := <-got; err != nil {
					t.Fatalf("a lock let go of while it waited was refused: %v", err)
				}
				if n := clk.Waiters(); n != 0 {
					t.Errorf("a lock taken left %d timers armed", n)
				}
			})
	}
	for _, exclusive := range []bool{false, true} {
		t.Run(fmt.Sprintf("exclusive %v: a lock another holds for a second is refused, and not taken after", exclusive),
			func(t *testing.T) {
				dir := t.TempDir()
				other := heldElsewhere(t, dir, true)
				clk := onClock()
				got := asked(clk, dir, exclusive)
				waiting(t, clk)
				clk.Advance(patience - time.Nanosecond)
				waiting(t, clk)
				clk.Advance(time.Nanosecond)
				if err := <-got; !errors.Is(err, syscall.EWOULDBLOCK) {
					t.Fatalf("a held lock gave %v, want it refused as held", err)
				}
				if n := clk.Waiters(); n != 0 {
					t.Errorf("a lock refused left %d timers armed", n)
				}
				other.Close()
				f, err := os.Open(dir)
				if err != nil {
					t.Fatal(err)
				}
				defer f.Close()
				if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
					t.Errorf("the directory is still locked after the wait was given up: %v", err)
				}
			})
	}
}

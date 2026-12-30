// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/clock/clocktest"
)

// A flood of requests that a fault holds back takes no goroutine each, and no more room than the bound, which is free again
// once the process that held them is gone.
func TestIPMIDelayedFlood(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "surface", ipmiWithLife))
	l := lanOf(t, r)
	var command []byte
	l.C.Outgoing = func(b []byte) [][]byte { command = b; return [][]byte{b} }
	if _, err := l.C.Command(l.Ctx, 6, 0x38, 0x8e, 4); err != nil {
		t.Fatal(err)
	}
	l.C.Outgoing = nil
	logged := len(r.n.ipmiLog())
	armed(t, r.n, `{"kind":"ipmi-latency","delay":"1h"}`)
	flood := ipmiDialled(t, r.n)
	defer flood.Close()
	for round := range 2 {
		for i := range maxDelayed + 40 {
			if _, err := flood.Write(command); err != nil {
				t.Fatal(err)
			}
			if i%32 == 0 {
				l.Pings("during the flood") // the socket's own buffer holds no more than a few hundred
			}
		}
		l.Pings("after the flood")
		wantFaultsApplied(t, r.n, "flooded", (round+1)*maxDelayed)
		if rows := len(r.n.ipmiLog()); rows != logged {
			t.Errorf("%d requests are logged as they wait, want none", rows-logged)
		}
		if round == 0 {
			ipmiSet(t, r.n, "restarting", 204)
			advancedBy(t, r.n, "30s")
			l.Pings("restarted")
			logged += maxDelayed
			if rows := len(r.n.ipmiLog()); rows != logged {
				t.Errorf("%d requests are logged after the restart, want %d", rows, logged)
			}
		}
	}
	faultsCleared(t, r.n)
	if _, err := l.C.Command(l.Ctx, 6, 0x38, 0x8e, 4); err != nil {
		t.Errorf("a command after the flood: %v", err)
	}
	advancedBy(t, r.n, "1h")
	l.Pings("after the delay")
	if rows := len(r.n.ipmiLog()); rows != logged+1+maxDelayed {
		t.Errorf("%d requests are logged, want %d after the one before", rows-logged-1, maxDelayed)
	}
}

// What waits is answered in the order it is due, and of those due at once in the order it came. What a process held that has
// ended goes first, whenever it is due.
func TestIPMIDelays(t *testing.T) {
	clk := clock.NewDriven(epoch)
	d := delays{clk: clk}
	var got strings.Builder
	for _, w := range []struct {
		name    string
		after   time.Duration
		process uint64
	}{{"c", 3 * time.Second, 1}, {"a", time.Second, 1}, {"d", 3 * time.Second, 1}, {"b", 2 * time.Second, 1},
		{"ended ", 4 * time.Second, 0}} {
		if !d.add(w.after, w.process, &datagram{}, func(bool) []byte { got.WriteString(w.name); return nil }) {
			t.Fatal("there is no room")
		}
	}
	takes := func(by time.Duration, want string) {
		t.Helper()
		clk.Advance(by)
		select {
		case <-d.due(time.Time{}):
		default:
			if want != "" {
				t.Errorf("nothing is due, want %q", want)
			}
		}
		got.Reset()
		for w, ok := d.next(1); ok; w, ok = d.next(1) {
			w.answer(true)
		}
		if got.String() != want {
			t.Errorf("answered %q, want %q", got.String(), want)
		}
	}
	takes(time.Second, "ended a")
	takes(time.Second-1, "")
	takes(1, "b")
	takes(time.Second/2, "")
	takes(5*time.Second, "cd")
	if d.due(time.Time{}) != nil {
		t.Error("a timer is armed with nothing that waits")
	}
}

// The one timer is for the sooner of what a latency holds back and of what else is next.
func TestIPMIDelaysNext(t *testing.T) {
	for held, next := range map[time.Duration]time.Duration{time.Second: 2 * time.Second, 2 * time.Second: time.Second} {
		clk := clock.NewDriven(epoch)
		d := delays{clk: clk}
		d.add(held, 1, &datagram{}, nil)
		due := d.due(epoch.Add(next))
		for at, want := range []int{0, 1} {
			if len(due) != want {
				t.Errorf("held back for %v with %v the next, after %d s there are %d words, want %d", held, next, at,
					len(due), want)
			}
			clk.Advance(time.Second)
		}
	}
}

// What waits is due at its instant, whatever the clock is advanced by while the timer is armed: all of the wait, or some.
func TestIPMIDelaysArmedAsTheClockMoves(t *testing.T) {
	for _, during := range []time.Duration{3 * time.Second, time.Second} {
		clk := clocktest.NewStepping(epoch)
		d := delays{clk: clk}
		d.add(3*time.Second, 1, &datagram{}, nil)
		clk.Next(during)
		due := d.due(time.Time{})
		clk.Advance(3*time.Second - during)
		if len(due) != 1 {
			t.Errorf("advanced by %v as it was armed, and to 3s, there is no word", during)
		}
	}
}

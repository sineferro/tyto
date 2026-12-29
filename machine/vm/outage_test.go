// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/backend"
)

// holds has the program hold the computer, as it answers to whoever begins to ask too.
func (r *orderedRig) holds() {
	r.gives(orderHold, "")
	r.change(func() { r.held = true })
}

// heldRig is one whose computer, in its first start, the program holds by its order 7.
func heldRig(t *testing.T) *orderedRig {
	t.Helper()
	r := newOrderedRig(t)
	f := r.start(r.v, 1)
	r.holds()
	<-f.Gone
	r.awaits(t, 7)
	r.wantHeld()
	return r
}

func (r *orderedRig) does(ops ...backend.Op) {
	for _, op := range ops {
		r.v.Do(order(op, 1))
	}
}

// runs starts the computer once more and requires a guest from its disk that nothing resets or ends, once the program is asked
// for what comes after its order n.
func (r *orderedRig) runs(n uint64) {
	r.t.Helper()
	f := r.start(r.v, 2)
	r.awaits(r.t, n)
	r.wantTold(r.v)
	if kernelOf(f) != nil || !f.Alive() || len(r.procs) != 0 {
		r.t.Errorf("the host has %q, lives: %v, and %d more came", kernelOf(f), f.Alive(), len(r.procs))
	}
}

func (r *orderedRig) wantOutages(n int) {
	r.t.Helper()
	if got := len(r.outages); got != n {
		r.t.Errorf("the program was told of %d losses of the AC, want %d", got, n)
	}
}

// lapses does op, which the program does not answer in its time, once timers of the VM wait and the program has what comes.
func lapses[T any](r *orderedRig, op backend.Op, timers int, comes <-chan T) {
	r.t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.does(op)
	}()
	must(r.t, r.clk.BlockUntil(timers, failsafe))
	within(r.t, "what the program has", func() { <-comes })
	r.clk.Advance(defaultLimits.control)
	within(r.t, "the end of "+string(op), func() { <-done })
}

func TestLossOfAC(t *testing.T) {
	const kill, dark, lit = backend.Kill, backend.Dark, backend.Lit
	t.Run("a held computer starts from its disk, once it is powered on, and the program is told once", func(t *testing.T) {
		r := heldRig(t)
		r.does(kill, dark, lit)
		if len(r.procs) != 0 {
			t.Error("a host was started before the computer was on")
		}
		r.runs(8)
		r.wantOutages(1)
	})
	t.Run("so does one that was off already", func(t *testing.T) {
		r := heldRig(t)
		r.does(kill)
		r.v.Do(order(backend.Start, 1)) // of a start that is over
		r.does(dark, lit)
		r.runs(8)
	})
	t.Run("what the program orders after it is carried out", func(t *testing.T) {
		r := heldRig(t)
		r.does(kill, dark, lit)
		f := r.start(r.v, 2)
		r.awaits(t, 8)
		r.gives(orderHold, "")
		<-f.Gone
		r.awaits(t, 9)
		r.wantHeld()
		r.wantOutages(1)
	})
	t.Run("an order of before that is on its way is over", func(t *testing.T) {
		for late, dark := range map[string]bool{orderHold: false, orderReset: false, orderBoot: false,
			"a reset in the dark": true} {
			r := newOrderedRig(t)
			r.start(r.v, 1)
			r.awaits(t, 6)
			if dark {
				r.does(kill, backend.Dark)
				r.awaits(t, 6)
				late = orderReset
			}
			r.v.ord <- struct{}{}
			r.gives(late, "")
			r.change(func() { r.held = late != orderReset })
			if !r.waitsIn("ordered") {
				t.Fatal("the order did not come")
			}
			r.v.stop(1)
			if !dark {
				r.v.darken()
			}
			r.v.lighten()
			r.v.begin(2, backend.Boot{}, backend.Attached{})
			<-r.v.ord
			f, last := r.next(), uint64(8)
			if late == orderReset {
				last = 7
			}
			r.awaits(t, last)
			r.wantTold(r.v)
			if kernelOf(f) != nil || !f.Alive() || r.v.isHeld() {
				t.Errorf("after a late %s the host has %q, lives: %v", late, kernelOf(f), f.Alive())
			}
		}
	})
	t.Run("a hold that comes while there is no AC ends as it is back, and one that comes later stands", func(t *testing.T) {
		r := newOrderedRig(t)
		r.start(r.v, 1)
		r.does(kill, dark)
		r.wantOutages(1)
		r.holds()
		r.does(lit)
		r.wantOutages(2)
		f := r.start(r.v, 2)
		r.awaits(t, 8)
		if !f.Alive() {
			t.Error("the host was ended")
		}
		r.v.Do(order(kill, 2))
		r.holds()
		r.awaits(t, 9)
		r.v.Do(order(backend.Start, 3))
		r.wantHeld()
		r.wantOutages(2)
		if strings.Contains(r.log.String(), "no program answers") {
			t.Errorf("the log holds %q", r.log.String())
		}
	})
	t.Run("so does one of a program that does not answer as the AC is back", func(t *testing.T) {
		r := newOrderedRig(t)
		r.start(r.v, 1)
		r.does(kill, dark)
		r.awaits(t, 6)
		r.holds()
		r.awaits(t, 7)
		r.change(func() { r.frozen = make(chan struct{}) })
		lapses(r, lit, 2, r.asked)
		r.start(r.v, 2)
	})
	t.Run("the orders of a program that knows of none stand", func(t *testing.T) {
		r := heldRig(t)
		r.outage = http.NotFound
		r.does(kill, dark)
		r.does(lit)
		r.v.Do(order(backend.Start, 2))
		r.wantHeld()
		r.wantTold(r.v)
		r.logs("orders: the program knows of no loss of the AC, and its orders stand: it answered 404\n")
		r.gives(orderReset, "")
		r.awaits(t, 8)
		r.wantTold(r.v, machine.ResetWithin{Computer: "host", Start: 2, Ask: 1})
	})
	t.Run("a program that does not answer has no hold here, and is told once it answers that it has", func(t *testing.T) {
		for knows, last := range map[bool]uint64{true: 8, false: 7} {
			r := heldRig(t)
			thaws := make(chan struct{})
			r.change(func() {
				r.outage = func(_ http.ResponseWriter, q *http.Request) { <-q.Context().Done() }
				r.frozen = thaws
			})
			r.does(kill)
			lapses(r, dark, 2, r.outages)
			lapses(r, lit, 3, r.asked)
			r.logs("orders: the program did not answer as it was told that the machine lost its AC, and its hold ends here\n")
			f := r.start(r.v, 2)
			broke := false
			r.change(func() {
				r.frozen = nil
				r.outage = func(w http.ResponseWriter, q *http.Request) {
					switch {
					case !broke:
						broke = true
						panic(http.ErrAbortHandler)
					case knows:
						r.losesPower(w, q)
					default:
						http.NotFound(w, q)
					}
				}
			})
			close(thaws)
			<-r.outages
			<-r.outages
			r.awaits(t, last)
			r.wantTold(r.v)
			if f.Alive() != knows || r.v.isHeld() == knows {
				t.Errorf("the program knows the call: %v, and the host lives: %v", knows, f.Alive())
			}
		}
	})
	t.Run("one that has begun anew since is not told, as it holds nothing", func(t *testing.T) {
		r := heldRig(t)
		r.server.Close()
		r.does(kill, dark, lit)
		f := r.start(r.v, 2)
		r.change(func() { r.number, r.order, r.held = 3, "", false })
		r.listen(t)
		r.awaits(t, 3)
		r.holds()
		<-f.Gone
		r.awaits(t, 4)
		r.wantHeld()
		r.wantOutages(0)
		if strings.Contains(r.log.String(), "begun anew") {
			t.Errorf("the log holds %q", r.log.String())
		}
	})
	t.Run("only a computer that a program orders things of follows it", func(t *testing.T) {
		for path, want := range map[string]bool{"": false, "/r/orders": true} {
			if got := (&VM{cfg: Config{Orders: path}}).FollowsAC(); got != want {
				t.Errorf("with orders at %q: %v", path, got)
			}
		}
	})
}

// A program that orders things as the AC goes and comes back agrees with the computer in the end.
func TestLossOfACWhileTheProgramOrders(t *testing.T) {
	r := newOrderedRig(t)
	r.putsOff()
	r.start(r.v, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 20 {
			r.holds()
			r.change(func() { r.number, r.order, r.held = r.number+1, orderReset, false })
		}
		r.holds()
	}()
	for n := uint64(1); n < 6; n++ {
		r.v.Do(order(backend.Kill, n))
		r.v.Do(order(backend.Dark, n))
		r.v.Do(order(backend.Lit, n))
		r.v.Do(order(backend.Start, n+1))
	}
	<-done
	r.mu.Lock()
	number, held := r.number, r.held
	r.mu.Unlock()
	r.awaits(t, number)
	if got := r.v.isHeld(); got != held {
		t.Errorf("the computer is held: %v, and by the program %v", got, held)
	}
}

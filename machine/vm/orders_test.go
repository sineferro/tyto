// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"slices"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/backend"
)

// A host's process, as far as a test is concerned, is in one of four states when an order comes, and live is how many
// goroutines the VM then has: the teller, and for each process those that drain its console, type at it and watch its monitor.
const (
	liveNone    = 1
	liveProcess = 4
)

type hostState struct {
	name  string
	setup func(r *rig, v *VM) *fake // returns the process it made, if any
}

var hostStates = []hostState{
	{"nothing runs", func(*rig, *VM) *fake { return nil }},
	{"runs", func(r *rig, v *VM) *fake { return r.start(v, 1) }},
	{"runs a later start", func(r *rig, v *VM) *fake {
		first := r.start(v, 1)
		second := r.start(v, 2)
		<-first.Gone
		return second
	}},
	{"guest off", func(r *rig, v *VM) *fake {
		f := r.start(v, 1)
		f.GuestShutdown()
		r.wantTold(v, off(1))
		return f
	}},
	{"process gone", func(r *rig, v *VM) *fake {
		f := r.start(v, 1)
		f.Die()
		r.wantTold(v, lost(1))
		return f
	}},
}

// Each sentence of what a backend is told about its orders, for every order in every state.
func TestOrders(t *testing.T) {
	var (
		started = []string{"qmp_capabilities", "cont"}
		nothing = []string(nil)
	)
	type want struct {
		spawn bool     // a process was started
		saw   []string // what the process that then stands was asked
		stays bool     // the process the state had still runs
	}
	for _, c := range []struct {
		state string
		order backend.Order
		want
	}{
		{"nothing runs", order(backend.Start, 1), want{true, started, false}},
		{"nothing runs", order(backend.Kill, 1), want{}},
		{"nothing runs", order(backend.Reset, 1), want{}},
		{"nothing runs", order(backend.Press, 1), want{}},
		{"nothing runs", order(backend.NMI, 1), want{}},

		{"runs", order(backend.Start, 2), want{true, started, false}},
		{"runs", order(backend.Start, 1), want{false, nothing, true}},
		{"runs", order(backend.Kill, 1), want{false, nothing, false}},
		{"runs", order(backend.Reset, 1), want{false, []string{"system_reset"}, true}},
		{"runs", order(backend.Press, 1), want{false, []string{"system_powerdown"}, true}},
		{"runs", order(backend.NMI, 1), want{false, []string{"inject-nmi"}, true}},

		{"runs a later start", order(backend.Start, 2), want{false, nothing, true}},
		{"runs a later start", order(backend.Kill, 1), want{false, nothing, true}},
		{"runs a later start", order(backend.Reset, 1), want{false, nothing, true}},
		{"runs a later start", order(backend.Press, 1), want{false, nothing, true}},
		{"runs a later start", order(backend.NMI, 1), want{false, nothing, true}},
		{"runs a later start", order(backend.Kill, 2), want{false, nothing, false}},

		{"guest off", order(backend.Start, 2), want{true, started, false}},
		{"guest off", order(backend.Kill, 1), want{false, nothing, false}},
		{"guest off", order(backend.Reset, 1), want{true, started, false}},
		{"guest off", order(backend.Press, 1), want{false, nothing, true}},
		{"guest off", order(backend.NMI, 1), want{false, nothing, true}},

		{"process gone", order(backend.Start, 2), want{true, started, false}},
		{"process gone", order(backend.Kill, 1), want{}},
		{"process gone", order(backend.Reset, 1), want{true, started, false}},
		{"process gone", order(backend.Press, 1), want{}},
		{"process gone", order(backend.NMI, 1), want{}},
	} {
		t.Run(c.state+"/"+string(c.order.Op)+" of "+string(rune('0'+c.order.Start)), func(t *testing.T) {
			r := newRig(t)
			v := r.open()
			var setup hostState
			for _, s := range hostStates {
				if s.name == c.state {
					setup = s
				}
			}
			old := setup.setup(r, v)
			if old != nil {
				old.Sync()
			}
			v.Do(c.order)
			standing := old
			if c.spawn {
				standing = r.next()
			}
			var saw []string
			if standing != nil {
				saw = standing.Sync()
			}
			if !slices.Equal(saw, c.saw) {
				t.Errorf("the process was asked %v, want %v", saw, c.saw)
			}
			if old != nil && c.state != "process gone" && old.Alive() != c.stays {
				t.Errorf("the old process lives: %v, want %v", old.Alive(), c.stays)
			}
			if len(r.procs) != 0 {
				t.Error("a process more than wanted was started")
			}
			r.wantTold(v)
			live := liveNone
			if standing != nil && standing.Alive() {
				live = liveProcess
			}
			v.settled(live)
			r.wantTold(v)
		})
	}
}

// onceReset is a word of the guest as it says it after one reset that the machine ordered of its start.
func onceReset(a machine.Act) machine.Act {
	switch w := a.(type) {
	case machine.GuestOff:
		w.Resets = 1
		return w
	case machine.GuestReset:
		w.Resets = 1
		return w
	case machine.GuestBoot:
		w.Resets = 1
		return w
	}
	return a
}

// timing is a driven clock that says when the VM waits for a reset to be told.
type timing struct {
	*clock.Driven
	waits chan struct{}
}

func (c timing) NewTimer(d time.Duration) clock.Timer {
	t := c.Driven.NewTimer(d)
	if d == resetWait {
		c.waits <- struct{}{}
	}
	return t
}

// A guest's words are counted as of the boot they are said in: a reset that the machine orders has not happened until the
// program tells of it, and it has the guest run whatever the guest did ahead of it.
func TestWordsAcrossReset(t *testing.T) {
	// resetting has the machine's first reset under way, of a guest that has handed over, and says when the order is done.
	resetting := func(t *testing.T) (*rig, *VM, *fake, <-chan struct{}) {
		r := newRig(t)
		r.configure(fakeConf{Silent: true})
		waits := make(chan struct{}, 8)
		c := r.config()
		c.Clock = timing{r.clk, waits}
		v := r.openWith(c)
		f := r.start(v, 1)
		done := make(chan struct{})
		go func() { v.Do(backend.Order{Op: backend.Reset, Start: 1, Resets: 1}); close(done) }()
		within(t, "the reset", func() { <-waits })
		return r, v, f, done
	}
	ended := func(t *testing.T, done <-chan struct{}) { within(t, "the order", func() { <-done }) }
	const ours = `{"guest": false, "reason": "host-qmp-system-reset"}`
	t.Run("what comes before the reset is told is the old boot's, and what comes after the new one's", func(t *testing.T) {
		r, v, f, done := resetting(t)
		say(f, bootLine)
		f.Sync()
		r.wantTold(v, booted(1, true))
		f.Event("RESET", ours)
		ended(t, done)
		say(f, bootLine)
		f.Sync()
		r.wantTold(v, onceReset(booted(1, true)))
		f.GuestReset()
		f.GuestShutdown()
		r.wantTold(v, onceReset(guestReset(1)), onceReset(off(1)))
	})
	t.Run("a guest that turned off ahead of the reset is started again, its off the old boot's", func(t *testing.T) {
		for name, then := range map[string]func(f *fake){
			"the program tells of the reset": func(f *fake) { f.Event("RESET", ours) },
			"the program ends":               func(f *fake) { f.Die() },
		} {
			t.Run(name, func(t *testing.T) {
				r, v, f, done := resetting(t)
				f.GuestShutdown()
				r.wantTold(v, off(1))
				then(f)
				ended(t, done)
				g := r.next()
				if got := g.Sync(); !slices.Equal(got, []string{"qmp_capabilities", "cont"}) {
					t.Errorf("the new process was asked %v", got)
				}
				g.GuestShutdown()
				r.wantTold(v, onceReset(off(1)))
			})
		}
	})
	t.Run("a guest's own reset in the same moment is taken as the one ordered, told of alone or beside it", func(t *testing.T) {
		for name, events := range map[string][]string{"alone": nil, "beside it": {ours}} {
			t.Run(name, func(t *testing.T) {
				r, v, f, done := resetting(t)
				f.GuestReset()
				for _, e := range events {
					f.Event("RESET", e)
				}
				ended(t, done)
				f.Sync()
				v.Do(order(backend.NMI, 1)) // its answer follows the events
				say(f, bootLine)
				f.Sync()
				r.wantTold(v, onceReset(booted(1, true)))
			})
		}
	})
	t.Run("a reset that the program never tells of has happened once the wait for it is up", func(t *testing.T) {
		r, v, f, done := resetting(t)
		r.clk.Advance(resetWait - time.Nanosecond)
		select {
		case <-done:
			t.Error("the order was over before the wait was")
		default:
		}
		r.clk.Advance(time.Nanosecond)
		ended(t, done)
		say(f, bootLine)
		f.Sync()
		r.wantTold(v, onceReset(booted(1, true)))
	})
	t.Run("a program that ends in the reset is a loss that the machine takes", func(t *testing.T) {
		r, v, f, done := resetting(t)
		f.Die()
		ended(t, done)
		r.wantTold(v, onceReset(lost(1)))

		// So it is where the loss is found ahead of the order's end.
		r, v, f, done = resetting(t)
		v.mu.Lock()
		p := v.cur
		v.mu.Unlock()
		v.lose(p, "")
		r.wantTold(v, onceReset(lost(1)))
		f.Die()
		ended(t, done)
		r.none(v)
		if len(r.procs) != 0 {
			t.Error("a process was started for a guest that the machine has turned off")
		}
	})
	t.Run("a guest that was off has the new count from its process on, and a new start has none", func(t *testing.T) {
		r := newRig(t)
		v := r.open()
		f := r.start(v, 1)
		f.GuestShutdown()
		r.wantTold(v, off(1))
		v.Do(backend.Order{Op: backend.Reset, Start: 1, Resets: 1})
		g := r.next()
		say(g, bootLine)
		g.Sync()
		r.wantTold(v, onceReset(booted(1, true)))
		h := r.start(v, 2)
		<-g.Gone
		h.GuestShutdown()
		r.wantTold(v, off(2))
	})
}

func TestKillOfAStartNeverGiven(t *testing.T) {
	r := newRig(t)
	v := r.open()
	f := r.start(v, 1)
	v.Do(order(backend.Kill, 5))
	if f.Alive() {
		t.Fatal("the kill of a later start left the process")
	}
	v.Do(order(backend.Start, 3))
	v.Do(order(backend.Start, 6))
	g := r.next()
	if got := g.Sync(); !slices.Equal(got, []string{"qmp_capabilities", "cont"}) || len(r.procs) != 0 {
		t.Errorf("the process was asked %v, and %d more started", got, len(r.procs))
	}
	r.wantTold(v)
}

// The number 0 is no start of a host's: a program run for one would be taken for the run that proves the settings, which nothing
// ends.
func TestResetOfNoStart(t *testing.T) {
	r := newRig(t)
	v := r.open()
	v.Do(backend.Order{Op: backend.Reset, Resets: 1})
	r.start(v, 1)
	within(t, "the end of the VM", v.Close)
}

// A kill that waits ends the start in front of it, whose program has not greeted: no clock is advanced in any of these.
func TestDoom(t *testing.T) {
	// hangs is a VM whose start n waits for the greeting of its program, and what closes once Do has returned from it.
	hangs := func(t *testing.T, n uint64) (*rig, *VM, *fake, <-chan struct{}) {
		t.Helper()
		r := newRig(t)
		v := r.open()
		r.configure(fakeConf{Hang: "greeting"})
		done := make(chan struct{})
		go func() { v.Do(order(backend.Start, n)); close(done) }()
		f := r.next()
		must(t, r.clk.BlockUntil(1, failsafe))
		return r, v, f, done
	}
	ended := func(t *testing.T, f *fake, done <-chan struct{}) {
		t.Helper()
		within(t, "the start", func() { <-done })
		if f.Alive() {
			t.Error("the process was left")
		}
	}
	t.Run("the program is gone, no loss is told, and the next start runs", func(t *testing.T) {
		r, v, f, done := hangs(t, 1)
		r.configure(fakeConf{})
		v.Doom(1)
		ended(t, f, done)
		v.Do(order(backend.Kill, 1))
		r.wantTold(v)
		r.start(v, 2).GuestShutdown()
		r.wantTold(v, off(2))
	})
	t.Run("a kill of a later start ends it too", func(t *testing.T) {
		r, v, f, done := hangs(t, 1)
		v.Doom(3)
		ended(t, f, done)
		r.wantTold(v)
	})
	t.Run("a kill of an older start leaves it", func(t *testing.T) {
		r, v, f, done := hangs(t, 2)
		v.Doom(1)
		if !f.Alive() {
			t.Error("the process was ended")
		}
		r.clk.Advance(time.Hour)
		ended(t, f, done)
		r.wantTold(v, lostFor(2, ungreeted))
	})
	t.Run("a start whose kill came first runs no program", func(t *testing.T) {
		r := newRig(t)
		v := r.open()
		v.Doom(1)
		v.Do(order(backend.Start, 1))
		v.Do(order(backend.Kill, 1))
		if len(r.procs) != 0 {
			t.Error("a process was started")
		}
		r.start(v, 2)
		r.wantTold(v)
	})
	t.Run("a program that has greeted is left to the kill itself", func(t *testing.T) {
		r := newRig(t)
		v := r.open()
		f := r.start(v, 1)
		v.Doom(1)
		v.Do(order(backend.Press, 1))
		if got := f.Sync(); !slices.Equal(got, []string{"system_powerdown"}) {
			t.Errorf("the program was asked %v", got)
		}
		v.Do(order(backend.Kill, 1))
		if f.Alive() {
			t.Error("the kill left the process")
		}
		r.wantTold(v)
	})
	t.Run("a VM that closes meanwhile leaves nothing", func(t *testing.T) {
		r, v, f, done := hangs(t, 1)
		go v.Doom(1)
		within(t, "the end of the VM", v.Close)
		ended(t, f, done)
		r.wantTold(v)
		noneLeft(t)
	})
}

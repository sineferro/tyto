// SPDX-License-Identifier: BSD-3-Clause

package update

import (
	"maps"
	"slices"
	"time"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

// retry is how long a reset waits, at the most, to be asked for again where the computer was in a transition: one may end with
// no event of the machine's.
const retry = time.Second

// owes says whether the controller has still to make a reset by itself for an image of f. A controller that was reset since f
// began remembers none of it. r.mu is held.
func (r *Runner) owes(f *flight) bool {
	return r.flying[f.run] == f && f.phase == PhaseActivate && f.held == "" && !f.reset && f.life == r.epoch &&
		slices.ContainsFunc(f.slots, func(sl slotRun) bool {
			return f.cfg.Rule(sl.component, sl.firmware).Reset.Class != ""
		})
}

// Next is the next instant after now at which an update goes on: the end of its verify or its apply, or the time to ask again
// for a reset that the controller could not make by itself.
func (r *Runner) Next(now time.Time) (next time.Time, any bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, f := range r.flying {
		at := f.until
		if r.owes(f) {
			at = now.Add(retry)
		}
		if at.After(now) && (!any || at.Before(next)) {
			next, any = at, true
		}
	}
	return next, any
}

// Follow has each update go on as far as the machine now stands, and the controller make the resets that it owes for it. The
// watcher of each does so too, but only once it has its turn, and a clock that is stepped has gone on by then.
func (r *Runner) Follow() {
	r.mu.Lock()
	var flashed []*flight
	for _, run := range slices.Sorted(maps.Keys(r.flying)) {
		if f := r.flying[run]; f.held == "" && (f.phase == PhaseApply || f.phase == PhaseActivate) {
			flashed = append(flashed, f)
		}
	}
	r.mu.Unlock()
	for _, f := range flashed {
		if r.watch(f) != nil {
			r.ask(f)
			r.watch(f) // what the reset made active
		}
	}
}

// due are the resets that the images of f wait for on the machine as it stands: the stronger of its computer's, and the
// controller's own, each with no class where there is none.
func (r *Runner) due(f *flight) (computer, own machine.Reset) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.owes(f) {
		return computer, own
	}
	view := r.c.Machine.View()
	for _, sl := range f.slots {
		if _, held := view.Value(statekey.Slot(sl.component, sl.firmware, statekey.Pending)); !held {
			continue
		}
		switch by := f.cfg.Rule(sl.component, sl.firmware).Reset; {
		case by.Class == machine.ControllerReset:
			own = by
		case by.Class == machine.DCCycle || computer.Class == "":
			computer = by
		}
	}
	return computer, own
}

// realise makes the resets that the images of f wait for, each once: its computer's first, as its own loses the memory of the
// update. It says whether the computer is in a transition, after which it is to be asked again; after any other refusal, and
// where the computer is off, the image waits for a reset as where the controller makes none.
func (r *Runner) realise(f *flight) (again bool) {
	computer, own := r.due(f)
	if computer.Class != "" && r.c.Reset(computer).Constraint == machine.InTransition {
		return true
	}
	r.made(f)
	if own.Class != "" {
		r.c.Reset(own)
	}
	return false
}

// made notes that the controller makes no more resets for f.
func (r *Runner) made(f *flight) {
	r.mu.Lock()
	defer r.mu.Unlock()
	f.reset = true
}

// ask has the controller make the resets it owes f, if any, and says whether it is to ask for one again. It waits for one that
// is being made already, and then asks too, which finds nothing owed.
func (r *Runner) ask(f *flight) (again bool) {
	r.mu.Lock()
	f.asked = f.asked || r.owes(f)
	asked := f.asked
	r.mu.Unlock()
	if !asked {
		return false
	}
	r.c.Itself(func() { again = r.realise(f) })
	r.mu.Lock()
	f.asked = false
	r.mu.Unlock()
	return again
}

// await has the controller make the resets it owes f, if any, and returns once there is more for f: a batch of the machine's, a
// stall that ended, or the time to ask for a reset again.
func (r *Runner) await(f *flight, more <-chan struct{}) {
	var due <-chan time.Time
	if r.ask(f) {
		t := r.c.Clock.NewTimer(retry)
		defer t.Stop()
		due = t.C()
	}
	select {
	case <-more:
	case <-due:
	case <-f.nudged:
	}
}

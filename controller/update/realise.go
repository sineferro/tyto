// SPDX-License-Identifier: BSD-3-Clause

package update

import (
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

// await has the controller make the resets it owes f, if any, and returns once there is more for f: a batch of the machine's, a
// stall that ended, or the time to ask for a reset again.
func (r *Runner) await(f *flight, more <-chan struct{}) {
	r.mu.Lock()
	owes, again := r.owes(f), false
	r.mu.Unlock()
	if owes {
		r.c.Itself(func() { again = r.realise(f) })
	}
	var due <-chan time.Time
	if again {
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

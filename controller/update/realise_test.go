// SPDX-License-Identifier: BSD-3-Clause

package update

import (
	"testing"

	"github.com/sineferro/tyto/machine"
)

// A controller owes the resets of an update that waits to be activated, from the end of its last apply, until it has made them
// or forgotten the update.
func TestOwes(t *testing.T) {
	for _, c := range []struct {
		name string
		set  func(*Runner, *flight)
		owes bool
	}{
		{"waiting for one", func(*Runner, *flight) {}, true},
		{"applying another image", func(_ *Runner, f *flight) { f.phase = PhaseApply }, false},
		{"held by a stall", func(_ *Runner, f *flight) { f.held = PhaseActivate }, false},
		{"with its resets made", func(_ *Runner, f *flight) { f.reset = true }, false},
		{"begun before a reset of the controller", func(r *Runner, _ *flight) { r.epoch++ }, false},
		{"no longer the controller's", func(r *Runner, _ *flight) { clear(r.flying) }, false},
		{"of a firmware whose reset is another's to make", func(_ *Runner, f *flight) { f.slots = f.slots[1:] }, false},
	} {
		r := New(Controller{}, nil)
		r.epoch = 3
		f := &flight{run: 1, phase: PhaseActivate, slots: []slotRun{{component: "bmc", state: slotWaiting},
			{component: "psu", state: slotWaiting}}}
		f.cfg = &Config{Rule: func(component, _ string) FlashRule {
			if component == "bmc" {
				return FlashRule{Reset: machine.Reset{Target: "bmc", Class: machine.ControllerReset}}
			}
			return FlashRule{}
		}}
		r.begin(f, Task{})
		c.set(r, f)
		if got := r.owes(f); got != c.owes {
			t.Errorf("an update %s: owes a reset %v, want %v", c.name, got, c.owes)
		}
		if got := r.restarting(); got != c.owes {
			t.Errorf("an update %s: the controller is to restart %v, want %v", c.name, got, c.owes)
		}
	}
}

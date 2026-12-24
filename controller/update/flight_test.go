// SPDX-License-Identifier: BSD-3-Clause

package update

import (
	"testing"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

// How far an image has come, by what the machine holds of it once a batch is taken.
func TestFlightJudge(t *testing.T) {
	const (
		applying = statekey.Key("gpu1.firmware.applying")
		pending  = statekey.Key("gpu1.firmware.pending")
		active   = statekey.Key("gpu1.firmware.active")
		fallback = statekey.Key("f:gpu1.fallback")
		dark     = statekey.Key("f:gpu1.dark")
	)
	type held map[statekey.Key]string
	for _, c := range []struct {
		name     string
		was      int
		recovery string
		holds    held
		state    int
		result   string
	}{
		{"its apply goes on, whatever an older cut left", slotApplying, "", held{applying: "v2", fallback: ""}, slotApplying, ""},
		{"another image applies", slotApplying, "", held{applying: "v3", pending: "v2"}, slotWaiting, ""},
		{"landed pending", slotApplying, "", held{pending: "v2", active: "v1"}, slotWaiting, ""},
		{"landed active", slotApplying, "", held{active: "v2"}, slotActive, ""},
		{"landed active, which is its recovery", slotApplying, "v2", held{active: "v2"}, slotActive, ""},
		{"nothing of it is left", slotApplying, "", held{active: "v1"}, slotEnded, ""},
		{"cut to dark, over a fallback", slotApplying, "", held{dark: "", fallback: ""}, slotEnded, "dark"},
		{"cut to its fallback", slotApplying, "", held{fallback: "", active: "v1"}, slotEnded, "fallback"},
		{"cut to its recovery", slotApplying, "boot", held{active: "boot"}, slotEnded, "recovery"},
		{"waiting for its reset", slotWaiting, "", held{pending: "v2", active: "v1"}, slotWaiting, ""},
		{"realised", slotWaiting, "", held{active: "v2"}, slotActive, ""},
		{"another pending in its place", slotWaiting, "", held{pending: "v3", active: "v1"}, slotEnded, ""},
		{"active already, whatever comes after", slotActive, "", held{active: "v3"}, slotActive, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := &flight{seen: map[statekey.Key]machine.Value{},
				slots: []slotRun{{component: "gpu1", firmware: "firmware", version: "v2", state: c.was}},
				cfg:   &Config{Rule: func(string, string) FlashRule { return FlashRule{Recovery: c.recovery} }}}
			for k, v := range c.holds {
				f.seen[k] = machine.Value{Text: v}
			}
			f.judge()
			if got := f.slots[0]; got.state != c.state || got.result != c.result {
				t.Errorf("the image is in state %d with the result %q, want %d with %q", got.state, got.result, c.state, c.result)
			}
		})
	}
}

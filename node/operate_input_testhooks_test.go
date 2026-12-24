// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"testing"

	"github.com/sineferro/roost/testing/machines"
)

// What the operator says an input reads is what the machine reads, whenever it was said, on whatever level the node is.
func TestOperatedInput(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "levels", machines.Replace("platforms/levels/hardware.yaml", "wiring:\n",
		"signals:\n  bmc.load0: {from: 2500, input: true}\n  bmc.total0: {from: \"sum(bmc.load0, 50)\"}\nwiring:\n")))
	reads := func(when, given, load, total string) {
		t.Helper()
		advancedBy(t, r.n, "1s")
		_, held := machineHolds(t, r.n)
		if held["i:bmc.load0"] != given || held["q:bmc.load0"] != load || held["q:bmc.total0"] != total {
			t.Errorf("%s the machine holds %q, and reads %q and %q; want %q, %q and %q", when, held["i:bmc.load0"],
				held["q:bmc.load0"], held["q:bmc.total0"], given, load, total)
		}
	}
	reads("with nothing given", "", "2500", "2550")
	adminWant(t, r.n, 204, "POST", "/admin/v1/machine/input", `{"signal":"bmc.load0","value":"3100"}`)
	reads("given a value", "3100", "3100", "3150")
	scheduled(t, r.n, "10s", "machine-input", `{"signal":"bmc.load0","value":"3200"}`)
	reads("before the scheduled one", "3100", "3100", "3150")
	advancedBy(t, r.n, "9s")
	reads("once it was due", "3200", "3200", "3250")
	adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
	reads("at another level", "3200", "3200", "3250")
	for _, body := range []string{`{"signal":"bmc.total0","value":"1"}`, `{"signal":"bmc.none","value":"1"}`,
		`{"signal":"bmc.load0","value":"2.5e-9"}`} {
		adminWant(t, r.n, 400, "POST", "/admin/v1/machine/input", body)
	}
}

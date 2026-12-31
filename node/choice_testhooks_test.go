// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/machine/vm"
	"github.com/sineferro/tyto/nodeapi/bodies"
)

// A computer that a card's choice keeps from running has its virtual machine ended at the reset that realises it, and the
// operator reads why; the reset that takes the choice back starts another.
func TestChoiceHalts(t *testing.T) {
	fs := hostsFaked(t)
	cfg := levelRig(t, "card")
	cfg.Host = &HostVM{Settings: vm.Settings{QEMU: "program"}, Directory: t.TempDir()}
	r := modelServed(t, cfg)
	n := r.n
	turn := func(value string) {
		t.Helper()
		adminWant(t, n, 204, "POST", "/admin/v1/machine/choose",
			`{"component":"card","choice":"mode","slot":"pending","value":"`+value+`"}`)
		for range 2 {
			adminWant(t, n, 204, "POST", "/admin/v1/machine/reset-button", `{"computer":"host"}`)
		}
		if got := r.Fetch(t, "POST", "/redfish/v1/Systems/1/Oem/Synthetic/Cycle", ""); got.Status/100 != 2 {
			t.Fatalf("the last reset = %d %s", got.Status, got.Body)
		}
	}
	was, _ := machineHolds(t, n)
	turn("Plain")
	if _, held := machineHolds(t, n); held["host.halted"] != "card.mode.active" || held["host.power"] != "on" {
		t.Errorf("the computer is %q, halted by %q; want it on, and the choice named", held["host.power"], held["host.halted"])
	}
	var seen []string
	for _, c := range adminRead[bodies.MachineChanges](t, n, fmt.Sprintf("machine/changes?after=%d", was.Seq)).Changes {
		if k := strings.TrimPrefix(c.Key, "card.mode."); k != c.Key || c.Key == "host.halted" {
			if c.Gone {
				k += " gone"
			} else {
				k += " " + *c.Value
			}
			seen = append(seen, k)
		}
	}
	if want := []string{"pending Plain", "passed 1", "passed 2", "active Plain", "host.halted card.mode.active", "passed gone",
		"pending gone"}; !slices.Equal(slices.Sorted(slices.Values(seen)), slices.Sorted(slices.Values(want))) {
		t.Errorf("the changes show %q, want %q", seen, want)
	}
	turn("Smart")
	if _, held := machineHolds(t, n); held["host.halted"] != "" {
		t.Errorf("the computer is halted by %q once the choice is taken back", held["host.halted"])
	}
	var got []string
	for _, o := range fs.opened()[0].Orders(t, 5) {
		got = append(got, fmt.Sprintf("%s %d", o.Op, o.Start))
	}
	if want := []string{"start 1", "reset 1", "reset 1", "kill 1", "start 2"}; !slices.Equal(got, want) {
		t.Errorf("the virtual machine was given %q, want %q", got, want)
	}
}

// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/tyto/machine/vm"
	"github.com/sineferro/tyto/nodeapi/bodies"
)

// An operator that follows the machine sees an install in its order, and the computer's virtual machine is ended for it and
// another started at its end.
func TestInstallFollowed(t *testing.T) {
	fs := hostsFaked(t)
	cfg := levelRig(t, "card")
	cfg.Host = &HostVM{Settings: vm.Settings{QEMU: "program"}, Directory: t.TempDir()}
	r := modelServed(t, cfg)
	was, _ := machineHolds(t, r.n)
	adminWant(t, r.n, 204, "POST", "/admin/v1/machine/install", `{"computer":"host","images":[`+
		`{"component":"disk","firmware":"os","version":"3.0"},{"component":"card","firmware":"nic","version":"41.0"}]}`)
	r.clk.Advance(time.Hour)
	var seen []string
	for _, c := range adminRead[bodies.MachineChanges](t, r.n, fmt.Sprintf("machine/changes?after=%d", was.Seq)).Changes {
		if !slices.Contains([]string{"disk.os.applying", "disk.os.active", "card.nic.pending", "host.halted",
			"host.boot-progress"}, c.Key) {
			continue
		}
		if c.Gone {
			seen = append(seen, c.Key+" gone")
		} else {
			seen = append(seen, c.Key+" "+*c.Value)
		}
	}
	if want := []string{"host.boot-progress Installing", "disk.os.applying 3.0", "host.halted install", "card.nic.pending 41.0",
		"disk.os.applying gone", "disk.os.active 3.0", "host.boot-progress PrimaryProcessorInitializationStarted",
		"host.halted gone", "host.boot-progress MemoryInitializationStarted"}; !slices.Equal(seen, want) {
		t.Errorf("the changes show %q, want %q", seen, want)
	}
	var got []string
	for _, o := range fs.opened()[0].Orders(t, 3) {
		got = append(got, fmt.Sprintf("%s %d", o.Op, o.Start))
	}
	if want := []string{"start 1", "kill 1", "start 2"}; !slices.Equal(got, want) {
		t.Errorf("the virtual machine was given %q, want %q", got, want)
	}
}

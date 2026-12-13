// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"testing"

	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/platform"
)

// The platform reads a computer's boot progress by the region word machine keys it by, which it cannot import.
func TestBootProgressIsTheWordPlatformReads(t *testing.T) {
	p := &platform.Platform{Hardware: platform.Hardware{
		Wiring:     map[string]platform.Wiring{"bmc": {Power: "host"}},
		Statechart: map[string]platform.Chart{"host": {Regions: []string{machine.PowerRegion, machine.BootProgress}}}}}
	if !p.Booting("bmc") {
		t.Error("a computer with the machine's boot progress region does not boot")
	}
}

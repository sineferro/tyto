// SPDX-License-Identifier: BSD-3-Clause

package platform_test

import (
	"testing"
)

func TestBooting(t *testing.T) {
	p := load(t, tree(nil), b1)
	for _, c := range []struct {
		name, controller string
		want             bool
	}{
		{"the controller powers a computer with a boot progress", "bmc", true},
		{"a controller that wires no power", "rly", false},
		{"a controller the platform lacks", "nope", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := p.Booting(c.controller); got != c.want {
				t.Errorf("Booting(%q) = %v, want %v", c.controller, got, c.want)
			}
		})
	}
	t.Run("a computer without a boot progress does not boot", func(t *testing.T) {
		q := load(t, tree(edit("hardware.yaml", "    regions: [power, boot-progress]\n", "    regions: [power]\n")), b1)
		if q.Booting("bmc") {
			t.Error("Booting(bmc) = true for a computer with no boot-progress region")
		}
	})
}

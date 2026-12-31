// SPDX-License-Identifier: BSD-3-Clause

//go:build linux && testhooks

package qemu

import "testing"

// A test run that asks for the reaper has it, or it would prove nothing of it.
func TestReaperWhereAsked(t *testing.T) {
	was := reaped
	t.Cleanup(func() { reaped = was })
	for _, reaped = range []bool{false, true} {
		if leads := ran(t).Leads; leads == reaped {
			t.Errorf("asked for a reaper: %t; the program leads its group: %t", reaped, leads)
		}
	}
}

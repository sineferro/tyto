// SPDX-License-Identifier: BSD-3-Clause

//go:build linux && !testhooks

package qemu

import "testing"

// On Linux the kernel ends a program with the thread that started it, so a program has no reaper, and leads its own group.
func TestNoReaperOnLinux(t *testing.T) {
	if !ran(t).Leads {
		t.Error("the program is in the group of another process")
	}
}

// SPDX-License-Identifier: BSD-3-Clause

// Package qemu says how tyto runs an emulator, which libhootl's package child does: without the settings of tyto's own, and in
// tests on Linux under the reaper of the other systems where they ask for it.
package qemu

import (
	"os"
	"slices"
	"strings"

	"github.com/sineferro/libhootl/qemu/child"
)

// Start is child.Start for an emulator of tyto's. It sets the command's Env and Reaped.
func Start(c child.Command) (*child.Process, error) {
	// A shell set up for capture holds a BMC's credentials in these, which are no business of the program's.
	c.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "TYTO_") })
	c.Reaped = reaped
	return child.Start(c)
}

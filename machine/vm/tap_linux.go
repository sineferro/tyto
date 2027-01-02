// SPDX-License-Identifier: BSD-3-Clause

package vm

import "github.com/sineferro/libhootl/net/tap"

const hasTaps = true

// openTap opens the tap named, as the program will, and lets it go. An interface that is not there is not made. A tap that
// is down is taken, as its maker may bring it up later.
func openTap(name string) error {
	if tap.Check(name) != nil {
		return &TapError{name}
	}
	return nil
}

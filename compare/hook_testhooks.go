// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package compare

import (
	"sync/atomic"
)

// OnCompared calls f each time a compare has compared a set, named set, before it asks whether its run has ended. nil
// undoes it.
func OnCompared(f func(set string)) { passing.Store(&f) }

var passing atomic.Pointer[func(set string)]

func setCompared(set string) {
	if f := passing.Load(); f != nil && *f != nil {
		(*f)(set)
	}
}

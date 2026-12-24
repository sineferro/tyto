// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package hooks

var compareSet slot[func(set string)]

// OnCompareSet calls f each time a compare has compared a set, named set, before it asks whether its run has ended. nil
// undoes it.
func OnCompareSet(f func(set string)) { compareSet.set(f) }

// CompareSet is what a compare calls once it has compared a set.
func CompareSet(set string) {
	if f := compareSet.get(); f != nil {
		f(set)
	}
}

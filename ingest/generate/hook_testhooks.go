// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package generate

import (
	"cmp"
	"sync/atomic"
)

// OnRowBound sets the most stated rows one binding reads, so that a test reaches the bound with fewer measures than a
// bundle may hold. 0 undoes it.
func OnRowBound(n int) { bound.Store(int64(n)) }

var bound atomic.Int64

func rowBound() int { return cmp.Or(int(bound.Load()), maxRows) }

// The bounds a package test lowers: the places rows bind and the pointers tried, and the scalars kept of every body, by
// count and by bytes.
var (
	maxPlaces, maxTries     = placeBound, tryBound
	maxTotal, maxTotalBytes = totalBound, totalByteBound
)

// literalIndex tries a row of a literal path at that path alone, and one of a literal pointer at that pointer alone. A
// test turns it off to hold the index to the try at every place.
var literalIndex = true

// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package generate

// rowBound is the most stated rows one binding reads.
func rowBound() int { return maxRows }

// The bounds a package test lowers: the places rows bind and the pointers tried, and the scalars kept of every body, by
// count and by bytes.
const (
	maxPlaces, maxTries     = placeBound, tryBound
	maxTotal, maxTotalBytes = totalBound, totalByteBound
)

// literalIndex tries a row of a literal path at that path alone, and one of a literal pointer at that pointer alone. A
// test turns it off to hold the index to the try at every place.
const literalIndex = true

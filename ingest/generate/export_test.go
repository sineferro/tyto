// SPDX-License-Identifier: BSD-3-Clause

package generate

// SetTotals sets the bounds of the scalars kept of every body, by count and by bytes, and returns what puts them back.
func SetTotals(scalars, bytes int) func() {
	s, b := maxTotal, maxTotalBytes
	maxTotal, maxTotalBytes = scalars, bytes
	return func() { maxTotal, maxTotalBytes = s, b }
}

// Kept is how many scalars of r the table keeps, and their bytes.
func Kept(r Resource) (int, int) {
	bd, ok := read(r, nil)
	if !ok {
		return -1, -1
	}
	return bd.kept, bd.bytes
}

// SetStatedBounds sets the bounds of the places stated rows bind and of the pointers tried against their templates,
// and returns what puts them back.
func SetStatedBounds(places, tries int) func() {
	p, t := maxPlaces, maxTries
	maxPlaces, maxTries = places, tries
	return func() { maxPlaces, maxTries = p, t }
}

// SetLiteralIndex sets whether a row of a literal path or pointer is tried there alone, and returns what puts it back.
func SetLiteralIndex(on bool) func() {
	was := literalIndex
	literalIndex = on
	return func() { literalIndex = was }
}

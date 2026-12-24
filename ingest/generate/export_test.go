// SPDX-License-Identifier: BSD-3-Clause

package generate

// Kept is how many scalars of r the table keeps, and their bytes.
func Kept(r Resource) (int, int) {
	bd, ok := read(r, nil)
	if !ok {
		return -1, -1
	}
	return bd.kept, bd.bytes
}

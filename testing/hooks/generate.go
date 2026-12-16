// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package hooks

var statedRows slot[int]

// OnStatedRows sets the most stated rows one binding reads, so that a test reaches the bound with fewer measures than a
// bundle may hold. 0 undoes it.
func OnStatedRows(n int) { statedRows.set(n) }

// StatedRows is the bound a binding reads its stated rows within where a test sets one, else 0.
func StatedRows() int { return statedRows.get() }

// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package trace

// Spent is what the trace and its sidecars hold of the limit's bytes: written, held for lines, or taken for bodies.
func (w *Writer) Spent() int64 {
	w.budget.Lock()
	defer w.budget.Unlock()
	return w.spent
}

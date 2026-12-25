// SPDX-License-Identifier: BSD-3-Clause

package machine

import "slices"

// Together does several acts, in their order, as one change that no reader sees a part of: all of them, or none where one is not
// taken. Its source must reach each, which is judged, as is what the act is of, by the machine as it was before the first. None
// of them is a Together, and each is a command of its own to a hook and in the history. An act that a hook declines is left out,
// and the others are done as if it had not been given: where one of them is then not taken, none is done, and the hook has
// declined none.
type Together struct{ Acts []Act }

// The machine takes one apart, so that it is no act of another.
func (Together) form(*Core, Source) (scope, bool) { return scope{}, false }
func (Together) do(*Core, *txn, Source) Result    { return invalid }

// All is the act that does each of acts: one by itself where there is one, nil for none.
func All(acts ...Act) Act {
	var out []Act
	for _, a := range acts {
		if t, ok := a.(Together); ok {
			out = append(out, t.Acts...)
		} else {
			out = append(out, a)
		}
	}
	switch len(out) {
	case 0:
		return nil
	case 1:
		return out[0]
	}
	return Together{Acts: slices.Clip(out)}
}

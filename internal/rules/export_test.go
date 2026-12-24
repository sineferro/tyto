// SPDX-License-Identifier: BSD-3-Clause

package rules

import "github.com/sineferro/tyto/internal/identity"

// Collect is every value a body's properties hold that the set classes, in document order.
func (s *Set) Collect(body []byte) (out []identity.Original, err error) {
	_, err = s.Walk(body, func(h Hit) {
		if h.Kind == Identify {
			out = append(out, h.Original)
		}
	})
	return out, err
}

// Count is the rules the file holds.
func (f File) Count() int { return len(f.Properties) }

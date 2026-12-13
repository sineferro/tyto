// SPDX-License-Identifier: BSD-3-Clause

package rules

import "github.com/sineferro/tyto/internal/identity"

// Collect is every value a body's properties hold that the set classes, in document order.
func (s *Set) Collect(body []byte) ([]identity.Original, error) { return s.collect(body) }

// Count is the rules the file holds.
func (f File) Count() int { return len(f.Properties) }

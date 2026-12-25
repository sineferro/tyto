// SPDX-License-Identifier: BSD-3-Clause

package scenario

import (
	"encoding/json"
	"strings"

	"github.com/sineferro/roost/format/scenariofile"
)

// lookup is the JSON value a placeholder stands for, and whether the name is in the closed set and has one now.
func (r *play) lookup(name string) ([]byte, bool) {
	switch saved, found := strings.CutPrefix(name, "$"); {
	case found:
		sv, ok := r.saved[saved]
		return sv.raw, ok && sv.raw != nil
	case name == "item":
		if r.item == nil {
			return nil, false
		}
		b, err := json.Marshal(*r.item)
		return b, err == nil
	}
	return r.s.Values(r.with, r.t.Roles)(name)
}

// text substitutes every placeholder of s as text.
func (r *play) text(s string) (string, bool) { return scenariofile.FillText(s, r.lookup) }

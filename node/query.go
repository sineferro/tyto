// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"maps"
	"time"

	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/rfbody"
)

// The most one expand may inline: bodies looked up, and bytes answered. Past either it is refused, as is any answer
// to a query past expandBytes. Answers to queries are built expandSlots at a time, each held until it is written; a
// query waits at most expandWait for its turn, on wall time as the socket guard runs.
const (
	expandBodies = 4096
	expandBytes  = 8 << 20
	expandSlots  = 4
	expandWait   = 10 * time.Second
)

// reached is rules with each type's levels marked captured where the capture holds an expand of a resource of that
// type, answered 2xx by r's controller, that reaches them: that depth is the capture's, not the profile's.
func reached(rules map[string]profile.Value[profile.Expansion], r controller.Reader) (
	out map[string]profile.Value[profile.Expansion]) {
	out = maps.Clone(rules)
	for _, c := range r.Expands() {
		q, err := rfbody.ParseQuery(c.Query)
		res, ok := r.Resource(c.Path)
		if err != nil || q.Expand == nil || !ok || res.Defect || c.Answer.Status/100 != 2 {
			continue
		}
		name := rfbody.TypeNamespace(res.Body)
		if e, ok := out[name]; ok && name != "" && q.Expand.Levels >= e.V.Levels {
			e.From = profile.Capture
			out[name] = e
		}
	}
	return out
}

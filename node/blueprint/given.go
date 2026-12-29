// SPDX-License-Identifier: BSD-3-Clause

package blueprint

import (
	"cmp"
	"encoding/json/jsontext"
	"slices"
	"strings"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/start/quantity"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/placement"
	"github.com/sineferro/tyto/ingest/recorded"
	"github.com/sineferro/tyto/machine"
)

// Whose is the key that tells the number from others: its part's where a part has it.
func (n Number) Whose() statekey.Key { return cmp.Or(n.Of, n.Key) }

// With is t, the capture that a node serves, with the numbers that it starts with at the places of those that no part has, each
// written as t has the one there. Those of parts are in t already.
func (bp *Blueprint) With(t *recorded.Tree, numbers map[statekey.Key]string) *recorded.Tree {
	var given []placement.Value
	for k, text := range numbers {
		if part, _, _ := k.Identity(); part != "" {
			continue
		}
		places := slices.Clone(bp.PlacesOf(k))
		for _, r := range bp.derived.Binding.Rows {
			if of, ok := r.Source.Key(); ok && of == k {
				places = append(places, controller.Place{Path: r.Path, Pointer: r.Pointer})
			}
		}
		for _, p := range places {
			r, _ := t.Store().Resource(t.Kept(p.Path))
			if was, held := textIn(r.Body, p.Pointer); held {
				lit, _ := jsontext.AppendQuote(nil, machine.WrittenAs(k, was, text)) // which Fits took
				given = append(given, placement.Value{Path: p.Path, Pointer: p.Pointer, JSON: lit})
			}
		}
	}
	if len(given) == 0 {
		return t
	}
	return placement.Written(t, given...)
}

// InFRU says whether a text of the BMC's FRU inventory device id is read where the number is.
func (mo *Model) InFRU(id uint8, n Number) bool {
	set := mo.ipmi()
	if set == nil {
		return false
	}
	devices, _ := set.Devices() // which the node's start took
	return slices.ContainsFunc(devices, func(d platform.Device) bool {
		return d.ID == id && slices.ContainsFunc(d.Bound, func(b platform.BoundText) bool {
			if strings.HasPrefix(b.Source, "/") {
				at := placeOf(&b.Source)
				for _, x := range mo.Numbered(at.Path) {
					if x.Pointer == at.Pointer {
						return x.Whose() == n.Whose()
					}
				}
				return false
			}
			k, _ := quantity.Source(b.Source).Key()
			return k == n.Whose()
		})
	})
}

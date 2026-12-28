// SPDX-License-Identifier: BSD-3-Clause

package blueprint

import (
	"cmp"
	"maps"
	"slices"
	"strings"

	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/ingest/recorded"
	"github.com/sineferro/tyto/machine"
)

// HardwareNumber is a number of the machine's hardware that may be changed, as it is at one instant.
type HardwareNumber struct {
	Name string         // as "serial" or "mac.P1"
	Keys []statekey.Key // that the machine holds it by, or does once it was changed
	// What has the number is the first of Part, Controller and Computer that is there, and the machine itself where none is.
	Part       string
	Controller answerer.ID
	Computer   string
	Text       string
	Baseline   *string // nil where it is not known, as of a part number that another bundle alone has a place for
	Places     []NumberPlace
}

// Hardware are the numbers of the machine at an instant, in the order of their first keys: those of its parts, and those that its
// resources show and no part has. Left out are those without a text, and those that own says no one else may give.
func (mo *Model) Hardware(at machine.Compared, own func(path, name string) bool) []HardwareNumber {
	var out []HardwareNumber
	for k, text := range at.Numbered().All() {
		part, name, _ := strings.Cut(k.Name(), ".")
		x := HardwareNumber{Name: name, Keys: []statekey.Key{k}, Part: part, Text: text, Places: mo.numbers().shown[k]}
		if began, has := at.BaselineOf(k); has {
			x.Baseline = new(alike(k, text, began))
		}
		out = append(out, x)
	}
	brings := map[statekey.Key]answerer.ID{}
	for id, all := range mo.owned() {
		for _, o := range all {
			brings[o.Key] = id
		}
	}
	found := map[statekey.Key]bool{}
	for _, path := range mo.NumberedPaths() {
		named, due := mo.Numbered(path), map[string]string{} // the names of those that nothing was found of yet, by pointer
		for name, x := range named {
			if x.Of == "" && !found[x.Key] && !own(path, name) {
				due[x.Pointer], found[x.Key] = name, true
			}
		}
		if len(due) == 0 {
			continue
		}
		for pointer, captured := range mo.captured(path, slices.Collect(maps.Keys(due))...) {
			x, text, began := named[due[pointer]], captured, captured
			if v, held := at.Value(x.Key); held {
				text, began = alike(x.Key, captured, v.Text), alike(x.Key, captured, mo.began(at, path, x))
			}
			if text == "" {
				continue
			}
			n := HardwareNumber{Name: due[pointer], Keys: mo.KeysOf(x.Key), Controller: brings[x.Key], Text: text,
				Baseline: &began, Places: mo.numbers().shown[x.Key]}
			n.Computer = mo.computerOf(n.Places)
			out = append(out, n)
		}
	}
	slices.SortFunc(out, func(a, b HardwareNumber) int { return cmp.Compare(a.Keys[0], b.Keys[0]) })
	return out
}

// alike is the number text written as like is, so that two of them that are one number are one text.
func alike(k statekey.Key, like, text string) string {
	return strings.Trim(machine.WrittenAs(k, like, text), " ")
}

// computerOf is the computer whose system, or what is below it, the first of places to be in one is in; "" for none.
func (mo *Model) computerOf(places []NumberPlace) string {
	for _, p := range places {
		for system, computer := range mo.systems {
			if below(p.Path, system) {
				return computer
			}
		}
	}
	return ""
}

// Capture is the capture as the node serves it.
func (mo *Model) Capture() *recorded.Tree { return mo.tree }

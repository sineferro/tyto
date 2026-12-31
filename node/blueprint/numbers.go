// SPDX-License-Identifier: BSD-3-Clause

package blueprint

import (
	"cmp"
	"maps"
	"slices"
	"strings"

	"github.com/sineferro/libhootl/encoding/jsondoc"
	"github.com/sineferro/roost/identity"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/ingest/replica"
	"github.com/sineferro/tyto/machine"
)

// NumberNames are the names of the numbers that a resource may show, and the pointers of the members that show each, the first
// that the resource has.
var NumberNames = map[string][]string{"mac": {"/MACAddress", "/Ethernet/MACAddress"}, "serial": {"/SerialNumber"},
	"part-number": {"/PartNumber"}, "uuid": {"/UUID"}}

// Number is a number that a resource of the capture shows at Pointer. Key is what the machine holds it by, or holds it by once it
// was given another: that of the part that has it, which Of is too, or else that of a place, and Of is empty.
type Number struct {
	Pointer string
	Key, Of statekey.Key
}

// numbers are the numbers of a capture by the path of the resource and their names, and the places at which each stands.
type numbers struct {
	named  map[string]map[string]Number
	places map[string][]controller.BoundProperty // that show a number with no row, or not by their row
	at     map[statekey.Key][]controller.Place   // the same by their keys
	keys   map[statekey.Key][]statekey.Key       // by the key of a number that no part has, those of all its places
	of     map[statekey.Key]statekey.Key         // the number of each of these
	alone  map[statekey.Key]bool                 // those that tell nothing from another: a placeholder, or a model's number
	shown  map[statekey.Key][]NumberPlace        // by the key of a number, a part's too, all the places that show it, in order
}

// NumberPlace is a place that shows a number, and the name that the resource has for it, "" where it has none.
type NumberPlace struct {
	controller.Place
	Name string
}

// Numbered are the numbers that the resource at path, in its kept form, shows by their names.
func (bp *Blueprint) Numbered(path string) map[string]Number { return bp.numbers().named[path] }

// NumberedPaths are the paths of the resources that show a number, in order.
func (bp *Blueprint) NumberedPaths() []string { return slices.Sorted(maps.Keys(bp.numbers().named)) }

// LookForNumbers has what the numbers of the capture are asked of ready. It takes a second or so of a large capture, for which
// the caller need hold no lock.
func (bp *Blueprint) LookForNumbers() { bp.numbers() }

// numbers looks for them once, when the first is asked for: most runs ask for none, and a capture is large.
func (bp *Blueprint) numbers() *numbers {
	bp.numbersOnce.Do(func() { bp.numbered = bp.findNumbers() })
	return bp.numbered
}

// hardwareNumber is one number of the capture as it tells hardware apart: what it is of, and its digits or its text.
type hardwareNumber struct {
	class identity.Class
	guid  bool // which is of the class of a serial number, and is none
	text  string
}

// mayBe says whether a place that shows a number of the kind f may show n. Of a place that tells no kind it says so of any.
func (n hardwareNumber) mayBe(f statekey.NumberKind) bool {
	switch f {
	case statekey.NoNumber:
		return true
	case statekey.SerialKind:
		return n.class == identity.Serial && !n.guid
	case statekey.NodeGUIDKind, statekey.PortGUIDKind:
		return n.guid
	case statekey.UUIDKind:
		return n.class == identity.UUID
	case statekey.MACKind:
		return n.class == identity.MAC
	}
	return false // a part number, which is the model's
}

// alike are the places of each number of the capture. A place that tells the kind of its number has one of that kind alone, by
// which any other joins it.
func (bp *Blueprint) alike(bound map[controller.Place]statekey.Key) map[hardwareNumber][]controller.Place {
	out, untold := map[hardwareNumber][]controller.Place{}, map[controller.Place][]hardwareNumber{}
	for _, p := range replica.Places(bp.capture) {
		if p.Class == identity.Serial && placeholder(p.Number) {
			continue
		}
		at := controller.Place{Path: p.Path, Pointer: p.Pointer}
		k, has := bound[at]
		if !has {
			k = keyOf(at)
		} else if !machine.IsNumber(k) {
			continue // a row shows something else there
		}
		f := machine.KindOf(k)
		for _, guid := range []bool{false, true} {
			n := hardwareNumber{p.Class, guid, p.Number}
			switch {
			case guid && p.Class != identity.Serial || !n.mayBe(f):
			case f == statekey.NoNumber:
				untold[at] = append(untold[at], n)
			default:
				out[n] = append(out[n], at)
			}
		}
	}
	joined := map[hardwareNumber][]controller.Place{}
	for at, may := range untold {
		if i := slices.IndexFunc(may, func(n hardwareNumber) bool { return out[n] != nil }); i >= 0 {
			joined[may[i]] = append(joined[may[i]], at)
		}
	}
	for n, places := range joined {
		out[n] = append(out[n], places...)
	}
	return out
}

// placeholder says whether the text of a serial number is none, but a word or zeros, by what the rows of a capture's serial
// numbers go by.
func placeholder(text string) bool {
	return !strings.ContainsAny(text, "0123456789") || strings.Trim(text, text[:1]) == ""
}

func (bp *Blueprint) findNumbers() *numbers {
	bound := map[controller.Place]statekey.Key{}
	for _, r := range bp.derived.Binding.Rows {
		if k, ok := r.Source.Key(); ok {
			if _, held := bp.derived.Values[k]; !held {
				continue // two parts have one number, which the machine holds by the key of the other's row
			}
			bound[controller.Place{Path: r.Path, Pointer: r.Pointer}] = k
		}
	}
	out := &numbers{named: map[string]map[string]Number{}, places: map[string][]controller.BoundProperty{},
		at: map[statekey.Key][]controller.Place{}, keys: map[statekey.Key][]statekey.Key{}, of: map[statekey.Key]statekey.Key{},
		alone: map[statekey.Key]bool{}}
	add := func(p controller.Place, k statekey.Key) {
		out.places[p.Path] = append(out.places[p.Path], controller.BoundProperty{Pointer: p.Pointer, Key: k,
			Kind: controller.Text})
		out.at[k] = append(out.at[k], p)
	}
	own := func(p controller.Place, number statekey.Key) {
		ks := []statekey.Key{keyOf(p)}
		if k, has := bound[p]; has {
			ks = append(ks, k)
		}
		for _, k := range ks {
			if _, has := out.of[k]; !has && machine.IsNumber(k) {
				out.of[k] = number
				out.keys[number] = append(out.keys[number], k)
			}
		}
	}
	at := map[controller.Place]Number{}
	for _, places := range bp.alike(bound) {
		n := oneNumber(places, bound)
		for _, p := range places {
			k, has := bound[p]
			if part, _, _ := k.Identity(); part != "" {
				continue // which its row shows, whoever else has one alike
			}
			at[p] = Number{p.Pointer, n.Key, n.Of}
			if !has || k != n.Key {
				add(p, n.Key)
			}
			if n.Of == "" {
				own(p, n.Key)
			}
		}
	}
	all := slices.Concat(slices.Collect(maps.Values(NumberNames))...)
	for r := range bp.capture.Lent() {
		if r.Defect != "" || r.Status/100 != 2 {
			continue
		}
		shown, _ := jsondoc.Fields(r.Body, all...)
		for name, pointers := range NumberNames {
			i := slices.IndexFunc(pointers, func(p string) bool {
				return shown[p].IsText
			})
			if i < 0 {
				continue
			}
			p := controller.Place{Path: r.Path, Pointer: pointers[i]}
			n, found := at[p]
			k, has := bound[p]
			switch part, _, _ := k.Identity(); {
			case part != "":
				n = Number{p.Pointer, k, k}
			case found:
			case has:
				n = Number{Pointer: p.Pointer, Key: k}
				own(p, k)
			default:
				// A placeholder, or a model's number, which others may have too: it is this place's alone.
				n = Number{Pointer: p.Pointer, Key: keyOf(p)}
				add(p, n.Key)
				own(p, n.Key)
			}
			if !machine.IsNumber(n.Key) {
				continue // a row shows something else there
			}
			if !found {
				out.alone[n.Key] = true
			}
			if out.named[r.Path] == nil {
				out.named[r.Path] = map[string]Number{}
			}
			out.named[r.Path][name] = n
		}
	}
	for _, ks := range out.keys {
		slices.Sort(ks)
	}
	out.shown = out.everyPlace(bound)
	return out
}

func (ns *numbers) everyPlace(bound map[controller.Place]statekey.Key) map[statekey.Key][]NumberPlace {
	names := map[controller.Place]string{}
	for path, named := range ns.named {
		for name, x := range named {
			names[controller.Place{Path: path, Pointer: x.Pointer}] = name
		}
	}
	out := map[statekey.Key][]NumberPlace{}
	add := func(k statekey.Key, p controller.Place) { out[k] = append(out[k], NumberPlace{p, names[p]}) }
	for k, places := range ns.at {
		for _, p := range places {
			add(k, p)
		}
	}
	for p, k := range bound {
		if machine.IsNumber(k) {
			add(cmp.Or(ns.of[k], k), p)
		}
	}
	for _, places := range out {
		slices.SortFunc(places, func(a, b NumberPlace) int {
			return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Pointer, b.Pointer))
		})
	}
	return out
}

// oneNumber is the number that stands at all of places: that of a part where one alone has it, else the one held by the key that
// a row gives one of them, or by that of the first place that tells the kind of the number.
func oneNumber(places []controller.Place, bound map[controller.Place]statekey.Key) Number {
	var n Number
	parts := map[string]bool{}
	slices.SortFunc(places, func(a, b controller.Place) int {
		return cmp.Or(cmp.Compare(rank(a), rank(b)), cmp.Compare(a.Path, b.Path), cmp.Compare(a.Pointer, b.Pointer))
	})
	var row statekey.Key
	for _, p := range places {
		k, has := bound[p]
		part, _, _ := k.Identity()
		switch {
		case part != "":
			parts[part] = true
			if n.Of == "" || k < n.Of {
				n.Of = k
			}
		case has:
			row = cmp.Or(row, k)
		case n.Key == "":
			n.Key = keyOf(p)
		}
	}
	if len(parts) == 1 {
		return Number{Key: n.Of, Of: n.Of}
	}
	return Number{Key: cmp.Or(row, n.Key)}
}

// rank is lowest for a place that has a name, and then for one whose member tells the kind of the number.
func rank(p controller.Place) int {
	for _, pointers := range NumberNames {
		if slices.Contains(pointers, p.Pointer) {
			return 0
		}
	}
	if machine.IsNumber(keyOf(p)) {
		return 1
	}
	return 2
}

func keyOf(p controller.Place) statekey.Key { return statekey.Quantity(p.Path + "#" + p.Pointer) }

// PlacesOf are the places without a row at which the number stands that the machine holds, or would hold, at k.
func (bp *Blueprint) PlacesOf(k statekey.Key) []controller.Place { return bp.numbers().at[k] }

// KeysOf are the keys that the machine holds the number of a place by, k among them: one for each place that shows it, as another
// bundle may have it at some of these alone.
func (bp *Blueprint) KeysOf(k statekey.Key) []statekey.Key {
	ns := bp.numbers()
	return ns.keys[ns.of[k]]
}

// Renumbered has the controllers show the numbers that the machine was given since it started, which they do not look for before.
func (mo *Model) Renumbered() { mo.renumbered.Store(true) }

// Restored is Renumbered where the machine holds, as from a snapshot, a number that it was given since it started. It gives what
// is to be done for each of a place to stand at all the places that show it here, which it may not have at another bundle.
func (mo *Model) Restored() (act machine.Renumber, due bool) {
	_, held := mo.Machine.State()
	if !slices.ContainsFunc(held, func(c machine.Change) bool {
		return machine.IsMark(c.Key) && c.Key.Class() == statekey.QuantityKey
	}) {
		return act, false
	}
	mo.Renumbered()
	act.Of = mo.Brought()
	act.Numbers = map[statekey.Key]string{}
	for _, c := range held {
		if part, _, _ := c.Key.Identity(); part != "" || !machine.IsNumber(c.Key) || !mo.given(c.Key) {
			continue
		}
		for _, k := range mo.KeysOf(c.Key) {
			if _, set := act.Numbers[k]; !set {
				act.Numbers[k] = machine.Bare(c.Key, c.Value.Text)
			}
		}
	}
	return act, len(act.Numbers) > 0
}

// given says whether the machine was given another number at k since it started.
func (mo *Model) given(k statekey.Key) bool {
	_, marked := mo.Machine.View().Value(machine.Renumbered(k))
	return marked
}

// Unbound are the places of path, in its kept form, that show a number that the machine was given since it started and that no
// row has there.
func (mo *Model) Unbound(path string) []controller.BoundProperty {
	if !mo.renumbered.Load() {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(mo.numbers().places[path]), func(b controller.BoundProperty) bool {
		return !mo.given(b.Key)
	})
}

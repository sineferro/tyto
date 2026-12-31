// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"maps"
	"slices"
	"strings"

	"github.com/sineferro/libhootl/encoding/jsondoc"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node/blueprint"
	"github.com/sineferro/tyto/nodeapi"
	"github.com/sineferro/tyto/operator"
)

// numbers are the numbers of the node's hardware as they are now: those of its parts, and those that its controllers' resources
// show and no part has, but for those that the firmware of an emulated controller has of its own.
func (n *Node) numbers() nodeapi.Numbers {
	n.modelNow().made.LookForNumbers()
	defer n.operated()()
	mo := n.model
	out := nodeapi.Numbers{Parts: map[string]map[string]string{}, Resources: map[string]map[string]string{}}
	for k, text := range mo.m.Numbered().All() {
		part, name, _ := strings.Cut(k.Name(), ".")
		put(out.Parts, part, name, text)
	}
	for _, path := range mo.made.NumberedPaths() {
		for name, text := range n.numbersAt(path, true) {
			put(out.Resources, path, name, text)
		}
	}
	out.Waiting = n.waiting(n.model)
	return out
}

func put(all map[string]map[string]string, of, name, text string) {
	if all[of] == nil {
		all[of] = map[string]string{}
	}
	all[of][name] = text
}

// own says whether the number that the resource at path, in its kept form, shows by the name is the firmware's own: the
// controller that answers it is emulated and brings the number with it, and its board has no place to give it in.
func (n *Node) own(mo *model, path, name string) bool {
	e := n.emulatedOf(mo.made.Capture().Owner(path))
	return e != nil && firmwares(mo, e.id, e.recipe, path, name)
}

// numbersAt are the numbers that the resource at path, in its kept form, shows now by their names, with what a client wrote,
// and none that a firmware has of its own. Without those of parts, a number that is empty is none either.
func (n *Node) numbersAt(path string, unowned bool) map[string]string {
	named := n.model.made.Numbered(path)
	if len(named) == 0 {
		return nil
	}
	pointers := make([]string, 0, len(named))
	for _, x := range named {
		pointers = append(pointers, x.Pointer)
	}
	shown, _ := jsondoc.Fields(n.lifeNow().ctl.Body(path, n.model.m.View()), pointers...)
	out := map[string]string{}
	for name, x := range named {
		f := shown[x.Pointer]
		if f.IsText && (!unowned || x.Of == "" && f.Text != "") && !n.own(n.model, path, name) {
			out[name] = strings.Trim(f.Text, " ")
		}
	}
	return out
}

// renumber gives the node's hardware the numbers given, all of them or none, and is those of the parts and the resources named
// as they are then.
func (n *Node) renumber(given nodeapi.Numbers) (nodeapi.Numbers, error) {
	n.modelNow().made.LookForNumbers()
	defer n.operated()()
	mo := n.model
	s := statement{held: mo.m.Numbered(), changed: map[statekey.Key]string{}, still: map[statekey.Key]string{}}
	for _, part := range slices.Sorted(maps.Keys(given.Parts)) {
		for _, name := range slices.Sorted(maps.Keys(given.Parts[part])) {
			k, err := statekey.Quantity(part+"."+name), operator.Invalid("invalid", machine.ErrNoRow)
			if of, _, _ := k.Identity(); of == part && platform.IsName(part) {
				err = s.part(k, given.Parts[part][name])
			}
			if err != nil {
				return nodeapi.Numbers{}, operator.At(operator.NumberAt{Part: part, Name: name}, err)
			}
		}
	}
	t := n.treeNow()
	for _, path := range slices.Sorted(maps.Keys(given.Resources)) {
		kept := t.Kept(path)
		shown := n.numbersAt(kept, false)
		for _, name := range slices.Sorted(maps.Keys(given.Resources[path])) {
			at := operator.NumberAt{Resource: path, Name: name}
			if n.own(mo, kept, name) {
				return nodeapi.Numbers{}, operator.At(at, errOwnNumber)
			}
			was, has := shown[name]
			if !has {
				return nodeapi.Numbers{}, operator.At(at, operator.Invalid("invalid", machine.ErrNoRow))
			}
			if err := s.place(mo.made.Numbered(kept)[name], was, given.Resources[path][name]); err != nil {
				return nodeapi.Numbers{}, operator.At(at, err)
			}
		}
	}
	if len(s.changed) > 0 {
		mo.made.Renumbered()
		if err := operator.Carried(n.actHeld(machine.Renumber{Numbers: n.everywhere(s), Of: mo.made.Brought()})); err != nil {
			return nodeapi.Numbers{}, err
		}
		n.forget(s)
	}
	return n.numbersOf(given), nil
}

// statement is what a call gives, by the keys of the numbers: those of parts, and those of places that show a number of no part.
type statement struct {
	held    machine.Parts
	changed map[statekey.Key]string // which are other than what is shown
	still   map[statekey.Key]string // of parts, given as they are, which another name for the number may contradict
}

// part takes text for the number k of a part.
func (s statement) part(k statekey.Key, text string) error {
	if err := s.held.Takes(k, text); err != nil {
		return operator.Invalid("invalid", err)
	}
	if s.held.Is(k, text) {
		s.still[k] = text
		return nil
	}
	return s.change(k, text)
}

// place takes text for the number x, which a resource shows as was. It may be what a client wrote there, over the number.
func (s statement) place(x blueprint.Number, was, text string) error {
	if machine.KindOf(x.Key).Same(was, text) {
		if held, of := maps.Collect(s.held.All())[x.Of]; of {
			s.still[x.Of] = held
		}
		return nil
	}
	if err := machine.KindOf(x.Key).Fits(was, text); err != nil {
		return operator.Invalid("invalid", err)
	}
	number := machine.Bare(x.Key, text)
	if x.Of != "" {
		if err := s.held.Takes(x.Of, number); err != nil {
			return operator.Invalid("invalid", err)
		}
	}
	return s.change(x.Key, number)
}

func (s statement) change(k statekey.Key, text string) error {
	if said, twice := s.changed[k]; twice && !machine.KindOf(k).Same(said, text) {
		return operator.Invalid("contradicted")
	}
	s.changed[k] = text
	return nil
}

// everywhere is what the machine is given for s: a number of no part at the key of each place that shows it, and of each that
// held it at a bundle before this one, which has none there.
func (n *Node) everywhere(s statement) map[statekey.Key]string {
	made, out := n.model.made, maps.Clone(s.still)
	in, held := n.model.m.State()
	strays := slices.DeleteFunc(held, func(c machine.Change) bool {
		part, _, _ := c.Key.Identity()
		return part != "" || !machine.IsNumber(c.Key) || len(made.KeysOf(c.Key)) > 0
	})
	for k, text := range s.changed {
		out[k] = text
		if part, _, _ := k.Identity(); part != "" {
			continue
		}
		for _, at := range made.KeysOf(k) {
			out[at] = text
		}
		was, has := in.Value(k)
		for _, c := range strays {
			if has && machine.KindOf(c.Key) == machine.KindOf(k) && machine.KindOf(k).Same(was.Text, c.Value.Text) {
				out[c.Key] = text
			}
		}
	}
	return out
}

// forget takes what clients set at the places of the numbers that s changed, and of those that followed, out of the controllers'
// settings, which would show over them.
func (n *Node) forget(s statement) {
	changed := slices.Collect(maps.Keys(s.changed))
	for k, text := range n.model.m.Numbered().All() {
		if !s.held.Is(k, text) {
			changed = append(changed, k)
		}
	}
	places := map[answerer.ID][]controller.Place{}
	for _, k := range changed {
		for _, p := range n.model.made.PlacesOf(k) {
			id := n.treeNow().Owner(p.Path)
			places[id] = append(places[id], p)
		}
	}
	for id, sim := range n.lifeNow().controllers() {
		sim.Forget(places[answerer.ID(id)])
	}
}

// numbersOf are the numbers now of the parts and the resources that given names, and all that wait.
func (n *Node) numbersOf(given nodeapi.Numbers) nodeapi.Numbers {
	out := nodeapi.Numbers{Parts: map[string]map[string]string{}, Resources: map[string]map[string]string{}}
	for k, text := range n.model.m.Numbered().All() {
		part, name, _ := strings.Cut(k.Name(), ".")
		if _, named := given.Parts[part]; named {
			put(out.Parts, part, name, text)
		}
	}
	for path := range given.Resources {
		out.Resources[path] = n.numbersAt(n.treeNow().Kept(path), false)
	}
	out.Waiting = n.waiting(n.model)
	return out
}

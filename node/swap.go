// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sineferro/roost/identity"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node/blueprint"
	"github.com/sineferro/tyto/operator"
)

// swapped is the part that a takes out of the machine, puts back or puts another in the place of, "" for any other act.
func swapped(a machine.Act) string {
	switch a := a.(type) {
	case machine.Reseat:
		return a.Component
	case machine.Replace:
		return a.Component
	case machine.Fault:
		if a.Name == statekey.FaultAbsent {
			return a.Target
		}
	}
	return ""
}

// replace puts a new part in the place of one, as a says, with the numbers given for the resources of the controller that it is,
// by their paths and names. What the part is not given, its serial number among it, is drawn.
func (n *Node) replace(a machine.Replace, resources map[string]map[string]string) error {
	defer n.operated()()
	if err := n.newNumbers(&a, resources); err != nil {
		return err
	}
	return operator.Carried(n.exchange(a, a.Component))
}

// exchange is the act a on part. Each simulated controller that part is or carries loses its power with it, and is held down
// across the act so that it answers nothing before it boots afresh. One that part is itself is another after a replacement. A
// BMC whose own image is on another part, and lights again as that is replaced, boots too. An emulated controller's emulator
// stops with it, and starts again on what that one held or, for another, on storage of its own. A replacement has its numbers by
// newNumbers.
func (n *Node) exchange(a machine.Act, part string) machine.Result {
	mo, l := n.model, n.lifeNow()
	rp, replaces := a.(machine.Replace)
	_, reseats := a.(machine.Reseat)
	c := machine.Command{From: machine.Source{Kind: machine.Operator}, Act: a}
	do := func() machine.Result {
		r := mo.m.Do(c)
		crashPoint(n.index, "act")
		if replaces && r.Outcome == machine.Applied {
			n.att.Armed.ClearPart(part)
			for _, id := range mo.m.Bodied(part) {
				n.renew(l, id, rp)
			}
		}
		return r
	}
	served := l.controllers()
	var ids []string
	for _, id := range mo.m.Controllers(part) {
		if e := n.emulatedOf(answerer.ID(id)); e != nil {
			act, another := do, replaces && slices.Contains(mo.m.Bodied(part), id)
			do = func() machine.Result { return e.Exchange(replaces || reseats, another, act) }
		} else if served[id] != nil {
			ids = append(ids, id)
		}
	}
	dark := replaces && n.emulatedOf(answerer.BMC) == nil && mo.dark(answerer.BMC)
	if dark && !slices.Contains(ids, string(answerer.BMC)) {
		ids = append(ids, string(answerer.BMC))
	}
	by, was, takes := map[string]string{}, map[string]bool{}, mo.m.Takes(c)
	for _, id := range ids {
		release := l.holdOne(id)
		defer func() { release(by[id]) }() // deferred, as in acHeld
		if was[id] = mo.m.Out(id); !replaces && takes {
			served[id].LosePower()
		}
	}
	r := do()
	if r.Outcome != machine.Applied {
		return r
	}
	for _, id := range ids {
		switch loses := slices.Contains(mo.m.Controllers(part), id); {
		case loses && !n.acOff() && (replaces || reseats || was[id] != mo.m.Out(id)):
			by[id] = controller.ByAC
		case !loses && !mo.dark(answerer.BMC):
			by[id] = controller.ByRecovery
		}
	}
	return r
}

// renew has the node hold of the controller id, whose part is another now by a, what it holds of one that was never used: whether
// it serves it, held down across the act, or holds its state aside. Of an emulated one that is what is not its firmware's, as
// its clock.
func (n *Node) renew(l *life, id string, a machine.Replace) {
	if e := n.emulatedOf(answerer.ID(id)); e != nil {
		other := uint32(0)
		if !n.model.m.StartPart(a.Component) {
			other = otherOf(a.Serial)
		}
		e.other.Store(other)
		release := l.holdOne(id)
		defer release("")
	}
	n.mu.Lock()
	if s, aside := n.dark[id]; aside {
		s.d, s.desync = s.d.Renewed(), nil
		n.dark = maps.Clone(n.dark)
		n.dark[id] = s
	}
	n.mu.Unlock()
	for _, p := range n.pins.List() {
		if p.Controller == id {
			_ = n.pins.Clear(p.Target)
		}
	}
	if b := n.model.beliefs[answerer.ID(id)]; b != nil {
		b.Renew()
	}
	r, relayed := l.relays[answerer.ID(id)]
	if relayed {
		if _, down := r.current(); down {
			if err := r.revive(l.ctx, true); err != nil {
				n.log("%s: it could not be built again, and stays down: %v", id, err)
				return
			}
			release := l.holdOne(id)
			defer release(controller.ByAC)
		}
		if r.load != nil {
			r.load.Reset()
		}
	}
	sim, served := l.controllers()[id]
	if !served {
		return
	}
	sim.Renew()
	if id != string(answerer.BMC) {
		return
	}
	for _, s := range l.surfaces() {
		s.Reset() // whatever acts end what its load left
	}
}

// newNumbers gives a, the replacement of a controller's part, the numbers that the new controller brings: its serial number,
// and at the places that show numbers of its own those given in resources, by path and name, or else drawn, as the machine
// draws a part's. The serial number that the first one has in the baseline brings back the numbers that it has there. A number
// that the firmware of an emulated controller has of its own is neither given nor held. Any other part brings its
// serial number alone here, and the machine draws the rest.
func (n *Node) newNumbers(a *machine.Replace, resources map[string]map[string]string) error {
	mo := n.model
	if err := mo.mayBring(a); err != nil {
		return err
	}
	own, firmwares := n.brought(a.Component)
	stated, err := n.statedOwn(a.Serial, own, firmwares, resources)
	if err != nil {
		return err
	}
	if len(mo.m.Bodied(a.Component)) == 0 {
		return mo.nextSerial(a)
	}
	started, was := mo.serialsBefore(a.Component, own, firmwares)
	if a.Serial == "" {
		for _, o := range own {
			if o.Name == "serial" {
				a.Serial = cmp.Or(a.Serial, stated[o.Key])
			}
		}
		a.Serial = cmp.Or(a.Serial, mo.m.NextSerial(a.Component, cmp.Or(started, was)))
	}
	if a.First = a.Serial == started; a.First {
		a.Places = mo.firstNumbers(own)
	} else {
		a.Places = mo.drawnNumbers(a, own, stated)
	}
	for _, o := range own {
		if o.Name == "serial" && o.Tells {
			text := ""
			if o.Began {
				text = o.Text
			}
			a.Places[o.Key] = machine.WrittenAs(o.Key, text, a.Serial)
		}
	}
	for _, o := range own {
		if text, given := stated[o.Key]; given {
			a.Places[o.Key] = machine.WrittenAs(o.Key, o.Text, text)
		}
	}
	a.Places = n.everywhere(statement{changed: a.Places, still: map[statekey.Key]string{}})
	mo.made.Renumbered()
	return nil
}

// mayBring says why a new part may not have the serial number or the identity that a states.
func (mo *model) mayBring(a *machine.Replace) error {
	if a.Serial != "" {
		if err := machine.Fits(statekey.Serial(a.Component), "", a.Serial); err != nil {
			return operator.At(operator.NumberAt{Part: a.Component, Name: "serial"}, operator.Invalid("invalid", err))
		}
	}
	for _, k := range slices.Sorted(maps.Keys(a.Identity)) {
		if err := mo.m.MayState(a.Component, k, a.Identity[k]); err != nil {
			at := operator.NumberAt{Part: a.Component, Name: strings.TrimPrefix(k.Name(), a.Component+".")}
			return operator.At(at, operator.Invalid("invalid", err))
		}
	}
	return nil
}

// brought are the numbers that go with the controllers that part is: own are the machine's to give, and firmwares those that
// the firmware of an emulated one has of its own.
func (n *Node) brought(part string) (own, firmwares []blueprint.Own) {
	for _, id := range n.model.m.Bodied(part) {
		for _, o := range n.model.made.OwnNumbers(answerer.ID(id)) {
			if n.own(n.model, o.Path, o.Name) {
				firmwares = append(firmwares, o)
			} else {
				own = append(own, o)
			}
		}
	}
	return own, firmwares
}

// statedOwn are the texts that resources give the numbers of own, by path and name, beside the serial number serial.
func (n *Node) statedOwn(serial string, own, firmwares []blueprint.Own,
	resources map[string]map[string]string) (map[statekey.Key]string, error) {
	t, stated := n.treeNow(), map[statekey.Key]string{}
	for _, path := range slices.Sorted(maps.Keys(resources)) {
		for _, name := range slices.Sorted(maps.Keys(resources[path])) {
			at, text := operator.NumberAt{Resource: path, Name: name}, resources[path][name]
			here := func(o blueprint.Own) bool { return o.Path == t.Kept(path) && o.Name == name }
			if slices.ContainsFunc(firmwares, here) {
				return nil, operator.At(at, errOwnNumber)
			}
			i := slices.IndexFunc(own, here)
			if i < 0 {
				return nil, operator.At(at, operator.Invalid("invalid", machine.ErrNoRow))
			}
			k := own[i].Key
			if err := machine.Fits(k, own[i].Text, text); err != nil {
				return nil, operator.At(at, operator.Invalid("invalid", err))
			}
			if said, twice := stated[k]; twice && machine.WrittenAs(k, said, text) != said {
				return nil, operator.At(at, operator.Invalid("contradicted"))
			}
			if name == "serial" && serial != "" && !machine.Same(k, serial, text) {
				return nil, operator.At(at, operator.Invalid("contradicted"))
			}
			stated[k] = machine.Bare(k, text)
		}
	}
	return stated, nil
}

// nextSerial gives a, of a part that is no controller, a serial number where it states none.
func (mo *model) nextSerial(a *machine.Replace) error {
	if a.Serial != "" {
		return nil
	}
	serial := statekey.Serial(a.Component)
	if _, held := mo.m.View().Value(serial); !held {
		return operator.ErrBody // no serial number tells such a part from another
	}
	first, _ := mo.m.BaselineOf(serial)
	a.Serial = mo.m.NextSerial(a.Component, strings.TrimSpace(first))
	return nil
}

// serialsBefore are the serial number that the controller of part has in the baseline, by its row or else by a place, and the
// one that a place without one there was given; "" for none.
func (mo *model) serialsBefore(part string, own, firmwares []blueprint.Own) (started, was string) {
	started = mo.made.Began()[statekey.Serial(part)]
	places := slices.SortedStableFunc(slices.Values(own), func(a, b blueprint.Own) int { return cmp.Compare(a.Key, b.Key) })
	for _, o := range slices.Concat(places, firmwares) {
		if o.Name == "serial" && o.Began {
			started = cmp.Or(started, o.Text)
		}
	}
	for _, o := range own {
		if o.Name == "serial" && o.Tells && !o.Began {
			was = cmp.Or(was, o.Now)
		}
	}
	return started, was
}

// firstNumbers are those of own that the machine holds, as in the baseline: a part number and a placeholder too, which no other
// controller brings.
func (mo *model) firstNumbers(own []blueprint.Own) map[statekey.Key]string {
	out := map[statekey.Key]string{}
	for _, o := range own {
		if _, held := mo.m.View().Value(o.Key); held && o.Text != "" {
			out[o.Key] = o.Text
		}
	}
	return out
}

// drawnNumbers are the addresses and UUIDs at the places of own for the new controller that a puts in, those of stated as given.
// None is an address of the baseline.
func (mo *model) drawnNumbers(a *machine.Replace, own []blueprint.Own, stated map[statekey.Key]string) map[statekey.Key]string {
	first, given := map[statekey.Key]string{}, map[statekey.Key]string{}
	for _, o := range own {
		switch {
		case !o.Tells || o.Name == "serial":
		case o.Began:
			first[o.Key] = o.Text
		default:
			given[o.Key] = o.Now
		}
	}
	has := map[string]bool{}
	have := func(text string) { has[machine.AddressOf(identity.Digits(text))] = true }
	for k, text := range mo.made.Began() {
		if _, its := first[k]; !its {
			have(text)
		}
	}
	for _, text := range first {
		have(text)
	}
	taken := func(address string) bool { return has[address] }
	out := mo.m.Drawn(a.Component, a.Serial, first, stated, taken)
	for _, text := range out {
		have(text)
	}
	// By themselves, so that the others are drawn as they would be without them.
	maps.Copy(out, mo.m.Drawn(a.Component, a.Serial, unbegun(given), stated, taken))
	return out
}

// unbegun are texts to draw by where the baseline has no number: the same for the places that were given one number, and none
// that tells what it was, so that a serial number brings the same numbers whichever controller it follows.
func unbegun(given map[statekey.Key]string) map[statekey.Key]string {
	out, texts := map[statekey.Key]string{}, map[string]string{}
	for _, k := range slices.Sorted(maps.Keys(given)) {
		number := identity.Digits(machine.Bare(k, given[k]))
		if _, has := texts[number]; !has {
			form := "00:00:00:00:00:%02x"
			if machine.KindOf(k) == statekey.UUIDKind {
				form = "00000000-0000-0000-0000-%012x"
			}
			texts[number] = fmt.Sprintf(form, len(texts)+1)
		}
		out[k] = texts[number]
	}
	return out
}

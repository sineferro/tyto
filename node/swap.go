// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"cmp"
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
	return operator.Carried(n.actHeld(a))
}

// exchange is the act a on part. Each simulated controller that part is or carries loses its power with it, and is held down
// across the act so that it answers nothing before it boots afresh. One that part is itself is another after a replacement. A
// BMC whose own image is on another part, and lights again as that is replaced, boots too. An emulated controller's emulator
// stops with it, and starts again on what that one held or, for another, on storage of its own.
func (n *Node) exchange(a machine.Act, part string) machine.Result {
	mo, l := n.model, n.lifeNow()
	rp, replaces := a.(machine.Replace)
	_, reseats := a.(machine.Reseat)
	if replaces && rp.Places == nil {
		if err := n.newNumbers(&rp, nil); err != nil {
			return machine.Result{Outcome: machine.Invalid}
		}
		a = rp
	}
	do := func() machine.Result {
		r := mo.m.Do(machine.Command{From: machine.Source{Kind: machine.Operator}, Act: a})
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
	by, was := map[string]string{}, map[string]bool{}
	for _, id := range ids {
		release := l.holdOne(id)
		defer func() { release(by[id]) }() // deferred, as in acHeld
		if was[id] = mo.m.Out(id); !replaces {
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
		e.other.Store(0)
		if !a.First {
			e.other.Store(otherOf(a.Serial))
		}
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
	mo, t := n.model, n.treeNow()
	var own, firmwares []blueprint.Own
	for _, id := range mo.m.Bodied(a.Component) {
		for _, o := range mo.made.OwnNumbers(answerer.ID(id)) {
			if n.own(n.model, o.Path, o.Name) {
				firmwares = append(firmwares, o)
			} else {
				own = append(own, o)
			}
		}
	}
	stated := map[statekey.Key]string{}
	for _, path := range slices.Sorted(maps.Keys(resources)) {
		for _, name := range slices.Sorted(maps.Keys(resources[path])) {
			at, text := operator.NumberAt{Resource: path, Name: name}, resources[path][name]
			here := func(o blueprint.Own) bool { return o.Path == t.Kept(path) && o.Name == name }
			if slices.ContainsFunc(firmwares, here) {
				return operator.At(at, errOwnNumber)
			}
			i := slices.IndexFunc(own, here)
			if i < 0 {
				return operator.At(at, operator.Invalid("invalid", machine.ErrNoRow))
			}
			k := own[i].Key
			if err := machine.Fits(k, own[i].Text, text); err != nil {
				return operator.At(at, operator.Invalid("invalid", err))
			}
			if said, twice := stated[k]; twice && machine.WrittenAs(k, said, text) != said {
				return operator.At(at, operator.Invalid("contradicted"))
			}
			stated[k] = machine.Bare(k, text)
		}
	}
	if len(mo.m.Bodied(a.Component)) == 0 {
		if a.Serial == "" {
			serial := statekey.Serial(a.Component)
			if _, held := mo.m.View().Value(serial); !held {
				return operator.ErrBody // no serial number tells such a part from another
			}
			first, _ := mo.m.BaselineOf(serial)
			a.Serial = mo.m.NextSerial(a.Component, strings.TrimSpace(first))
		}
		return nil
	}
	first, serials := map[statekey.Key]string{}, map[statekey.Key]string{}
	for _, o := range own {
		switch {
		case o.Name == "serial" && !o.Alone:
			serials[o.Key] = o.Text
		case (o.Name == "mac" || o.Name == "uuid") && !o.Alone:
			first[o.Key] = o.Text
		}
	}
	began := mo.made.Began()
	started := began[statekey.Serial(a.Component)]
	for _, k := range slices.Sorted(maps.Keys(serials)) {
		started = cmp.Or(started, serials[k])
	}
	for _, o := range firmwares {
		if o.Name == "serial" && !o.Alone {
			started = cmp.Or(started, o.Text)
		}
	}
	if a.Serial == "" {
		for _, o := range own {
			if o.Name == "serial" {
				a.Serial = cmp.Or(a.Serial, stated[o.Key])
			}
		}
		a.Serial = cmp.Or(a.Serial, mo.m.NextSerial(a.Component, started))
	}
	a.Places = maps.Clone(first)
	if a.First = a.Serial == started; a.First {
		for _, o := range own {
			if _, held := mo.m.View().Value(o.Key); held && o.Text != "" {
				a.Places[o.Key] = o.Text // a part number and a placeholder too, which no other brings
			}
		}
	} else {
		has := map[string]bool{}
		for k, text := range began {
			if _, its := first[k]; !its {
				has[machine.AddressOf(identity.Digits(text))] = true
			}
		}
		// The new one may not have an address of the first one's either.
		for _, text := range first {
			has[machine.AddressOf(identity.Digits(text))] = true
		}
		a.Places = mo.m.Drawn(a.Component, a.Serial, first, stated, func(address string) bool { return has[address] })
	}
	for k, text := range serials {
		a.Places[k] = machine.WrittenAs(k, text, a.Serial)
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

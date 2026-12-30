// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"errors"
	"maps"
	"slices"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/machine/fw"
	"github.com/sineferro/tyto/operator"
)

// updates is what the operator arms of the node's firmware updates, held to what the platform at the node's level could use.
// What is armed is in the ledger, which a level move keeps.
type updates struct {
	ledger *update.Ledger
	clk    clock.Clock
	// at gives f the platform at the node's level, with the operator's other acts held off until it returns.
	at func(f func(*platform.Platform) error) error
}

// updates is the node's firmware updates as the operator reads and arms them.
func (n *Node) updates() *operator.Updates {
	return updates{n.ledger, n.clk, func(f func(*platform.Platform) error) error {
		n.opmu.Lock()
		defer n.opmu.Unlock()
		if n.behind == nil {
			return f(n.model.pl)
		}
		pl := *n.model.pl
		pl.Sets = maps.Clone(pl.Sets)
		delete(pl.Sets, string(n.behind.id)) // its firmware takes its updates, and meets nothing that is armed
		return f(&pl)
	}}.tables()
}

func (u updates) tables() *operator.Updates {
	l := u.ledger
	takes := func(pl *platform.Platform) error {
		if len(updaters(pl, "")) == 0 {
			return operator.Conflict("no-updates")
		}
		return nil
	}
	phases := func(pl *platform.Platform) error {
		if !phased(pl, "") {
			return operator.Conflict("no-phases")
		}
		return nil
	}
	return &operator.Updates{
		Expected: ledgerTable[update.Expectation]{u, takes, u.expect, l.ClearExpect, l.ClearExpects},
		Refusals: ledgerTable[update.Arming]{u, takes, u.refuse, l.ClearRefuse, l.ClearRefuses},
		Stalls:   ledgerTable[update.Stalling]{u, phases, u.stall, l.ClearStall, l.ClearStalls},
		Report:   l.Report, Counts: l.Counts,
	}
}

// ledgerTable is a table of the node's ledger as the operator arms and clears it.
type ledgerTable[A any] struct {
	updates
	used  func(*platform.Platform) error // the conflict of a platform no controller of which could use an entry
	arm   func(*platform.Platform, A) (int, error)
	clear func(id int) error
	all   func()
}

// do is f, on a node a controller of which could use an entry; on any other, a conflict.
func (t ledgerTable[A]) do(f func(*platform.Platform) error) error {
	return t.at(func(pl *platform.Platform) error {
		if err := t.used(pl); err != nil {
			return err
		}
		return f(pl)
	})
}

func (t ledgerTable[A]) Arm(a A) (id int, err error) {
	err = t.do(func(pl *platform.Platform) error { id, err = t.arm(pl, a); return err })
	return id, err
}

func (t ledgerTable[A]) Clear(id int) error {
	return t.do(func(*platform.Platform) error { return notHeld(t.clear(id)) })
}

func (t ledgerTable[A]) ClearAll() error {
	return t.do(func(*platform.Platform) error { t.all(); return nil })
}

// errNoRefusal is an expectation of a refusal no controller of the node states.
var errNoRefusal = operator.Invalid("no-refusal", errors.New("node: a refusal no controller states"))

// errComponent is a refusal armed for a component no controller it may apply to flashes.
var errComponent = operator.Invalid("no-component",
	errors.New("node: no such component flashed by a controller that takes updates"))

// expect has the ledger hold e. One it cannot take for want of room, or of a digest already held, is a conflict.
func (u updates) expect(pl *platform.Platform, e update.Expectation) (int, error) {
	if e.Refuse != "" && !refusesAs(pl, "", e.Refuse) {
		return 0, errNoRefusal
	}
	id, err := u.ledger.Expect(e)
	switch {
	case errors.Is(err, update.ErrExpectFull):
		err = operator.Conflict("expectations-full", err)
	case errors.Is(err, update.ErrExpectRepeat):
		err = operator.Conflict("already-expected", err)
	}
	return id, err
}

// refuse arms the refusal a names, at the node's time. The form must be one a controller that takes updates states, and
// the controller and component, where given, ones of the node's, the component flashed by a controller the refusal may
// apply to: any other is a bad request. A controller that takes no updates, and a node that holds all the refusals it can,
// are conflicts.
func (u updates) refuse(pl *platform.Platform, a update.Arming) (int, error) {
	set, ok := pl.Sets[a.Controller]
	switch {
	case a.Controller != "" && !ok:
		return 0, errController
	case ok && set.Capabilities.FirmwareUpdate == nil:
		return 0, operator.Conflict("no-capability")
	case a.Component != "" && !flashes(pl, a.Controller, a.Component):
		return 0, errComponent
	case !refusesAs(pl, a.Controller, a.Form):
		return 0, errNoRefusal
	}
	id, err := u.ledger.Refuse(a, u.clk.Now())
	return id, armsFull(err)
}

// stall arms the stall s names, at the node's time, as refuse arms a refusal: the controller and component, where given,
// must be the node's, the component flashed by a controller the stall may apply to. A node no controller of which, of
// those it may apply to, runs its updates in phases is a conflict.
func (u updates) stall(pl *platform.Platform, s update.Stalling) (int, error) {
	_, ok := pl.Sets[s.Controller]
	switch {
	case s.Controller != "" && !ok:
		return 0, errController
	case !phased(pl, s.Controller):
		return 0, operator.Conflict("no-phases")
	case s.Component != "" && !flashes(pl, s.Controller, s.Component):
		return 0, errComponent
	}
	id, err := u.ledger.Stall(s, u.clk.Now())
	return id, armsFull(err)
}

// armsFull is err, as the operator answers it: a ledger with no room to arm more is a conflict with its state.
func armsFull(err error) error {
	if errors.Is(err, update.ErrArmFull) {
		return operator.Conflict("arms-full", err)
	}
	return err
}

// updaters are the controllers of pl that take firmware updates, or the one named alone where it does, each as its set
// states it.
func updaters(pl *platform.Platform, controller string) map[string]*platform.FirmwareUpdate {
	out := map[string]*platform.FirmwareUpdate{}
	for id, s := range pl.Sets {
		if u := s.Capabilities.FirmwareUpdate; u != nil && (controller == "" || id == controller) {
			out[id] = u
		}
	}
	return out
}

// refusesAs says whether the controller, or any controller where none is named, states the refusal name.
func refusesAs(pl *platform.Platform, controller, name string) bool {
	for _, u := range updaters(pl, controller) {
		if _, ok := u.Refusals[name]; ok {
			return true
		}
	}
	return false
}

// flashes says whether the controller, or any controller where none is named, takes updates and flashes the component.
func flashes(pl *platform.Platform, controller, component string) bool {
	for id := range updaters(pl, controller) {
		if slices.ContainsFunc(fw.Reported(&pl.Hardware, id), func(sl fw.Slot) bool { return sl.Component == component }) {
			return true
		}
	}
	return false
}

// phased says whether the controller, or any controller where none is named, takes firmware updates in phases.
func phased(pl *platform.Platform, controller string) bool {
	for _, u := range updaters(pl, controller) {
		if u.Phases != nil {
			return true
		}
	}
	return false
}

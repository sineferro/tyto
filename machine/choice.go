// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine/backend"
	"github.com/sineferro/tyto/machine/fw"
)

// Choose sets a choice of a component to one of its values. A controller stages it, in the pending slot; the operator sets
// either, the active one as a fixture needs. A staged value is the active one after the last of the resets that realise the
// choice, and one that no reset need realise is active at once, whichever slot is named. The active value staged takes away
// what is staged, and any value staged waits for all of the resets anew. A controller sets none of a part that is out or dark.
type Choose struct{ Component, Choice, Slot, Value string }

func (a Choose) form(m *Core, _ Source) (scope, bool) {
	return scope{flash: []string{a.Component}, active: a.Slot == statekey.Active},
		slices.Contains(m.hw.Components[a.Component].Choices[a.Choice].Values, a.Value) &&
			(a.Slot == statekey.Active || a.Slot == statekey.Pending)
}

func (a Choose) do(m *Core, tx *txn, from Source) Result {
	if from.Kind != Operator {
		if r := reachable(tx, a.Component); r.Outcome != "" {
			return r
		}
	}
	active, pend, passed := choiceKeys(a.Component, a.Choice)
	if a.Slot == statekey.Active || !m.hw.Components[a.Component].Choices[a.Choice].Holds(statekey.Pending) {
		tx.put(active, a.Value)
		if tx.text(pend) != a.Value {
			return Result{}
		}
	}
	tx.clear(passed)
	if tx.text(active) == a.Value {
		tx.drop(pend)
	} else {
		tx.put(pend, a.Value)
	}
	return Result{}
}

// ChooseAll sets several choices as one act, each as Choose sets it alone: all of them, or none where one is not taken. It is
// refused as Contradicted where it gives one choice two values.
type ChooseAll struct{ Choices []Choose }

func (a ChooseAll) form(m *Core, from Source) (scope, bool) {
	var of scope
	for _, c := range a.Choices {
		one, ok := c.form(m, from)
		if !ok {
			return scope{}, false
		}
		of.flash, of.active = append(of.flash, one.flash...), of.active || one.active
	}
	return of, len(a.Choices) > 0
}

func (a ChooseAll) do(m *Core, tx *txn, from Source) Result {
	values := map[Choose]string{}
	for _, c := range a.Choices {
		of := c
		of.Value = ""
		if was, given := values[of]; given && was != c.Value {
			return refused(Contradicted)
		}
		values[of] = c.Value
		if r := c.do(m, tx, from); r.Outcome != "" {
			return r
		}
	}
	return Result{}
}

func choiceKeys(part, choice string) (active, pend, passed statekey.Key) {
	return statekey.Slot(part, choice, statekey.Active), statekey.Slot(part, choice, statekey.Pending),
		statekey.Slot(part, choice, statekey.Passed)
}

// realiseChoices takes each staged value of those of parts that are there and fed one step on where ev, which ends, is a reset
// that its next step waits for, and makes it active at the last. A part's power coming back is one step, whatever brings it: tx
// takes none a second one, and a part whose computer is yet to come on keeps the steps that the power-on takes for it.
func (m *Core) realiseChoices(tx *txn, parts []string, ev string) {
	for _, part := range parts {
		if _, out := tx.get(statekey.Faulted(part, statekey.FaultAbsent)); out || m.unfed(tx.lostFeeds, part) {
			continue
		}
		choices := m.hw.Components[part].Choices
		for _, name := range slices.Sorted(maps.Keys(choices)) {
			active, pend, passed := choiceKeys(part, name)
			v, staged := tx.get(pend)
			if !staged {
				continue
			}
			if _, stepped := tx.over[passed]; stepped {
				continue
			}
			n, _ := strconv.Atoi(tx.text(passed))
			steps := choices[name].RealisedBy
			if !fw.Realises(steps[n], ev) || fw.Realises(steps[n], string(DCCycle)) && m.unpowered(tx, part) {
				continue
			}
			if n++; n < len(steps) {
				tx.put(passed, strconv.Itoa(n))
				continue
			}
			tx.put(active, v.Text)
			tx.drop(pend)
			tx.clear(passed)
		}
	}
}

// unpowered says whether part is of a computer that is off, for a cycle too, or on its way on.
func (m *Core) unpowered(tx *txn, part string) bool {
	for id := range m.hw.Computers {
		if is := tx.text(statekey.Region(id, statekey.PowerRegion)); (is == statekey.PowerOff || is == statekey.PoweringOn) &&
			m.PartOf(id, part) {
			return true
		}
	}
	return false
}

// unchoose puts every choice of a part at the value it starts at: it is a new part.
func (m *Core) unchoose(tx *txn, part string) {
	choices := m.hw.Components[part].Choices
	for _, name := range slices.Sorted(maps.Keys(choices)) {
		active, pend, passed := choiceKeys(part, name)
		tx.put(active, choices[name].Values[0])
		tx.clear(pend)
		tx.clear(passed)
	}
}

// startChoices gives each choice that vals holds no active value of the one it starts at.
func (m *Core) startChoices(vals map[statekey.Key]Value) {
	for id, c := range m.hw.Components {
		for name, ch := range c.Choices {
			k := statekey.Slot(id, name, statekey.Active)
			if _, ok := vals[k]; !ok {
				vals[k] = Value{Text: ch.Values[0], Validity: Valid}
			}
		}
	}
}

// chosen says whether each choice in vals holds values of its own, a staged one other than the active one, and a count of
// resets only of a staged one and short of the last.
func (m *Core) chosen(vals map[statekey.Key]Value) bool {
	for id, c := range m.hw.Components {
		for name, ch := range c.Choices {
			active, pend, passed := choiceKeys(id, name)
			v := vals[active]
			if v.Validity != Valid || !slices.Contains(ch.Values, v.Text) {
				return false
			}
			next, staged := vals[pend]
			if staged && (next.Text == v.Text || !slices.Contains(ch.Values, next.Text)) {
				return false
			}
			n, counted := vals[passed]
			if counted && (!staged || !countText(n.Text) || len(n.Text) > 1 || n.Text >= strconv.Itoa(len(ch.RealisedBy))) {
				return false
			}
		}
	}
	return true
}

// halts leaves a computer that its hardware has run only while a guard holds with power and nothing started, where the guard
// does not hold as it would start, and says whether it did. What keeps it is the text of its halted region.
func (m *Core) halts(tx *txn, at time.Time, computer string) bool {
	g, stated := m.pl.runs[computer]
	if !stated || Met(tx.get, g) {
		return false
	}
	tx.put(statekey.Region(computer, statekey.Halted), string(g.Key))
	if _, hasBoot := tx.get(statekey.Region(computer, statekey.BootProgress)); hasBoot {
		m.progress(tx, computer, statekey.BootNone, at)
	}
	tx.cancel(computer, evAsk)
	m.told(tx, computer, backend.Kill)
	return true
}

func (tx *txn) halted(computer string) bool {
	_, ok := tx.get(statekey.Region(computer, statekey.Halted))
	return ok
}

// haltedRight says whether each computer that vals holds halted is one that its hardware may halt: by the key that keeps it from
// running, with no boot begun, or by an install, in its state, which one of installs ends unless the power goes; with power, and
// nothing under way but a power-off. No other has an install.
func (m *Core) haltedRight(vals map[statekey.Key]Value, ends map[string]string, installs map[string]bool) bool {
	for id := range m.hw.Computers {
		why, halted := vals[statekey.Region(id, statekey.Halted)]
		if !halted {
			if installs[id] {
				return false
			}
			continue
		}
		power := vals[statekey.Region(id, statekey.PowerRegion)].Text
		boot, hasBoot := vals[statekey.Region(id, statekey.BootProgress)]
		by, state, due := string(m.pl.runs[id].Key), statekey.BootNone, false
		if in := m.hw.Hosts[id].Install; in != nil && why.Text == statekey.Installing {
			by, state, due = statekey.Installing, in.State, power == statekey.PowerOn
		}
		if by == "" || why.Text != by || hasBoot && boot.Text != state || installs[id] != due ||
			power != statekey.PowerOn && power != statekey.PoweringOff || ends[id] != "" && ends[id] != "power-off" {
			return false
		}
	}
	return true
}

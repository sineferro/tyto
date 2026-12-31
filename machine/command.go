// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"maps"
	"path"
	"slices"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
)

// Command is one write to machine state, from one source.
type Command struct {
	From Source
	Act  Act
}

// Source is who issued a command. ID names the controller or computer by its platform id, which the machine
// checks against that caller's wiring; the operator and the scheduler have none.
type Source struct {
	Kind SourceKind
	ID   string
}

// SourceKind is the class of a command's issuer.
type SourceKind string

const (
	Operator   SourceKind = "operator"
	Controller SourceKind = "controller"
	Computer   SourceKind = "computer"
	Scheduler  SourceKind = "scheduler"
)

// Act is what a command asks for. Only this package defines acts. An act is not changed once given to Do.
//
// Three things are asked of a command, in this order, and the first that fails answers it: whether its act has a form that
// it can have, whether its source reaches what the act is of, and whether the machine then does it.
type Act interface {
	// form says what the act is of when from gives it, and false where it is malformed or names nothing the machine has.
	form(m *Core, from Source) (scope, bool)
	// do has tx do the act, which from gave and reaches. It answers with no outcome, or where tx is not to be committed with the
	// command's answer.
	do(m *Core, tx *txn, from Source) Result
}

// scope is what an act is of, which its source must reach. An act of none of it is the operator's alone.
type scope struct {
	computer string   // a computer, whose controller reaches it
	own      string   // a controller, which alone reaches itself
	flash    []string // parts, reached by a controller whose wiring flashes all of them
	active   bool     // of flash: an active slot, which no controller writes
	sensors  bool     // what is told of the sensors, which any controller that is wired reaches
	seats    []string // parts, to have a link or a seat, that must not be out

	guest              Guest  // the guest whose word it is, and no other's
	resets             uint64 // how many resets the guest has been through
	anyReset, anyStart bool   // of guest: whether the word is taken whatever resets came since, and of any start there was
}

// Result is how the machine answered a command. Constraint is the id of the hardware constraint that refused it, or Stopped. Of
// a host reset or a DC cycle that is applied it is empty where the reset begins, and else says why it added nothing: InTransition
// where one is under way already, statekey.PowerOff where the computer is off and stays so, or Skipped.
type Result struct {
	Outcome    Outcome
	Constraint string
	At         statekey.Key // of LimitOrder and LimitRange, the limit or the hysteresis whose number is refused
}

// Outcome is a command's result class; every outcome but Applied changed nothing.
type Outcome string

const (
	Applied     Outcome = "applied"
	Refused     Outcome = "refused"     // a request the hardware would not carry out
	Unreachable Outcome = "unreachable" // outside the caller's wiring or computer
	Invalid     Outcome = "invalid"     // an unknown target or a malformed argument
)

// Progress is a computer's boot progress reaching a state, as its host reports it. The machine issues it
// as the cause of a POST step; Do takes it from no one.
type Progress struct{ Computer, State string }

// The machine alone makes a progress, as a cause.
func (Progress) form(*Core, Source) (scope, bool) { return scope{}, false }
func (Progress) do(*Core, *txn, Source) Result    { return invalid }

// owned is c with its own copy of every slice and map its act holds, so that no one outside the machine can
// change a command once given, nor one read from the history.
func owned(c Command) Command {
	switch a := c.Act.(type) {
	case Stage:
		a.Settings = maps.Clone(a.Settings)
		c.Act = a
	case BootOrder:
		a.Entries = slices.Clone(a.Entries)
		c.Act = a
	case Boot:
		a.Order = slices.Clone(a.Order)
		c.Act = a
	case Flash:
		a.Images = slices.Clone(a.Images)
		c.Act = a
	case Install:
		a.Images = slices.Clone(a.Images)
		c.Act = a
	case ChooseAll:
		a.Choices = slices.Clone(a.Choices)
		c.Act = a
	case Replace:
		a.Identity, a.Places = maps.Clone(a.Identity), maps.Clone(a.Places)
		c.Act = a
	case Renumber:
		a.Numbers, a.Of = maps.Clone(a.Numbers), maps.Clone(a.Of)
		c.Act = a
	case Links:
		a.Links, a.Ports = slices.Clone(a.Links), slices.Clone(a.Ports)
		c.Act = a
	case SetInputs:
		a.Inputs = slices.Clone(a.Inputs)
		c.Act = a
	case SetThresholds:
		a.Numbers = maps.Clone(a.Numbers)
		c.Act = a
	case SetAlarm:
		a.Alarm = ownedAlarm(a.Alarm)
		c.Act = a
	case Together:
		a.Acts = slices.Clone(a.Acts)
		for i, one := range a.Acts {
			a.Acts[i] = owned(Command{Act: one}).Act
		}
		c.Act = a
	}
	return c
}

// Tick is the scheduler's 1 s tick, the cause of the batch that samples the signals.
type Tick struct{}

// The machine alone makes a tick, as a cause.
func (Tick) form(*Core, Source) (scope, bool) { return scope{}, false }
func (Tick) do(*Core, *txn, Source) Result    { return invalid }

// InTransition is the constraint that refuses a power request of a computer with another under way, unless it asks for the
// same or turns the power off under a start or a reset.
const InTransition = "transition"

// Skipped is the constraint of a DC cycle that is applied by doing nothing, as the computer's guard on it keeps it.
const Skipped = "skipped"

// Contradicted is the constraint that refuses an act which gives one choice two values.
const Contradicted = "contradicted"

// Moved is the constraint that refuses an order DoSeen was given from a power of the computer's that it has left.
const Moved = "moved"

var invalid = Result{Outcome: Invalid}

// Stopped is the constraint of a machine whose writer has stopped, for which every command is invalid.
const Stopped = "stopped"

var stopped = Result{Outcome: Invalid, Constraint: Stopped}

// apply runs one command: first every transition due by now, then the command, whole.
func (m *Core) apply(c Command) Result {
	if w, ok := c.Act.(GuestWrote); ok {
		return m.wrote(c, w)
	}
	now := m.now()
	m.drain(now)
	return m.take(c, now)
}

// take runs c at now, once every transition due by then is applied.
func (m *Core) take(c Command, now time.Time) Result {
	tx, r := m.run(c, now)
	if tx == nil {
		return r
	}
	if h := m.hooks.by[c.From.ID]; c.From.Kind == Controller && h != nil {
		kept, commit := ask(h, tx, now)
		if len(kept) < len(tx.done) {
			m.release(tx)
			tx = nil
			if len(kept) > 0 {
				if tx, r = m.run(Command{From: c.From, Act: Together{Acts: kept}}, now); tx == nil {
					return r
				}
			}
		}
		// Before the machine's own, so that what the hook holds back can land at an act of the same command.
		if commit != nil {
			commit()
		}
	}
	if tx != nil {
		m.finish(tx, now, now)
	}
	return r
}

// ask is the acts of tx that h does not decline, and what h does once the command is taken.
func ask(h Hook, tx *txn, now time.Time) (kept []Act, commit func()) {
	asked := make([]Asked, len(tx.done))
	for i, d := range tx.done {
		asked[i] = Asked{Command: d.cause, Changes: d.changes, Targets: d.targets}
	}
	declined, commit := h.Take(asked, now)
	for i, a := range asked {
		if !slices.Contains(declined, i) {
			kept = append(kept, a.Act)
		}
	}
	return kept, commit
}

// run is c at now, as far as a transaction goes: the transaction it would commit, or none and the answer where the
// machine takes nothing of it. It changes nothing but the transaction, which has done each act of a Together in turn.
func (m *Core) run(c Command, now time.Time) (*txn, Result) {
	acts := []Act{c.Act}
	if all, ok := c.Act.(Together); ok {
		acts = all.Acts
	}
	r := invalid
	for _, act := range acts {
		if r = m.gate(Command{From: c.From, Act: act}); r.Outcome != "" {
			return nil, r
		}
	}
	if len(acts) == 0 {
		return nil, r
	}
	tx := m.begin(now)
	for i, act := range acts {
		if i > 0 {
			tx.goOn()
		}
		if r = act.do(m, tx, c.From); r.Outcome != "" {
			m.release(tx)
			return nil, r
		}
		m.relink(tx)
		m.did(tx, Command{From: c.From, Act: act})
	}
	return tx, Result{Outcome: Applied, Constraint: r.Constraint}
}

// gate checks a command's form and whether its source may make it: it answers one that may not be made, and no other.
func (m *Core) gate(c Command) Result {
	if c.Act == nil {
		return invalid
	}
	s, ok := c.Act.form(m, c.From)
	switch {
	case !ok:
		return invalid
	case s.guest.Computer != "":
		return m.heard(c.From, s)
	}
	switch c.From.Kind {
	case Operator:
		// A part off the bus has no link to set and no seat to sit badly in.
		for _, part := range s.seats {
			if _, out := m.head.Value(statekey.Faulted(part, statekey.FaultAbsent)); out {
				return refused(statekey.FaultAbsent)
			}
		}
		return Result{}
	case Controller:
		return m.wired(c.From.ID, s)
	case Computer:
		return Result{Outcome: Unreachable}
	}
	return invalid
}

// wired is whether a controller reaches what an act is of, by its wiring.
func (m *Core) wired(controller string, s scope) Result {
	w, wired := m.hw.Wiring[controller]
	switch {
	case !wired:
		return Result{Outcome: Unreachable}
	case m.head.text(statekey.UnitPower) == statekey.ACOff:
		// A controller with no AC is dark: nothing it was asked before the loss may land after it.
		return refused(statekey.ACOff)
	case m.out(m.head.Value, controller):
		return refused(statekey.FaultAbsent)
	case s.sensors, s.own != "" && s.own == controller || s.computer != "" && s.computer == w.Power:
		return Result{}
	case s.flash == nil || slices.ContainsFunc(s.flash, func(part string) bool { return !flashes(w, part) }):
		return Result{Outcome: Unreachable}
	case s.active:
		return refused("active-slot")
	}
	return Result{}
}

func (m *Core) isComputer(id string) bool { _, ok := m.hw.Computers[id]; return ok }

func (m *Core) isPart(id string) bool { _, ok := m.hw.Components[id]; return ok }

// holds says whether id is a part that holds firmware.
func (m *Core) holds(id, firmware string) bool {
	return slices.Contains(m.hw.Components[id].Firmware, firmware)
}

// flashes says whether a controller's wiring lets it write the part's firmware.
func flashes(w platform.Wiring, part string) bool {
	return slices.ContainsFunc(w.Flash, func(p string) bool { ok, _ := path.Match(p, part); return ok })
}

func refused(constraint string) Result { return Result{Outcome: Refused, Constraint: constraint} }

// refuse answers a request the hardware does not carry out. An operator's physical act is never refused: it
// happens, to no effect, and nothing is published.
func refuse(physical bool, constraint string) Result {
	if physical {
		return Result{Outcome: Applied}
	}
	return refused(constraint)
}

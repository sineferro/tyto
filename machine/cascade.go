// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"encoding/json"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sineferro/tyto/machine/backend"
	"github.com/sineferro/tyto/machine/fw"
	"github.com/sineferro/tyto/platform"
)

// InTransition is the constraint that refuses a power request of a computer whose own is still under way.
const InTransition = "transition"

// Moved is the constraint that refuses an order DoSeen was given from a power of the computer's that it has left.
const Moved = "moved"

var invalid = Result{Outcome: Invalid}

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
	if h := m.hooks[c.From.ID]; c.From.Kind == Controller && h != nil {
		if changes := m.delta(tx, m.head); !h.Take(c, changes, tx.order, now) {
			return r
		}
	}
	m.commit(tx, c, now, now)
	return r
}

// run is c at now, as far as a transaction goes: the transaction it would commit, or none and the answer where the
// machine takes nothing of it. It changes nothing but the transaction.
func (m *Core) run(c Command, now time.Time) (*txn, Result) {
	if r, ok := m.gate(c); !ok {
		return nil, r
	}
	tx := m.begin(now)
	var r Result
	switch a := c.Act.(type) {
	case Feed:
		m.feed(tx, a)
	case Power:
		r = m.power(tx, now, a, c.From.Kind == Operator && (a.Op == Button || a.Op == ButtonHold))
	case Reset:
		if a.Class == ControllerReset {
			r = m.realiseOwn(tx, a)
		} else {
			r = m.reset(tx, now, a, c.From.Kind == Operator && a.Class == ACCycle)
			if r.Outcome == Refused && c.From.Kind == Operator && a.Class == HostReset {
				r = refuse(true, r.Constraint) // the reset button is pressed whatever the machine would do
			}
		}
	case Flash:
		r = m.flash(tx, now, a)
	case WriteSlot:
		slot := a.Slot
		if m.pl.slots[Slot(a.Component, a.Firmware, slot)] == fw.None {
			slot = Active
		}
		if slot == Active {
			m.activate(tx, a.Component, a.Firmware, a.Version)
			break
		}
		tx.put(Slot(a.Component, a.Firmware, slot), a.Version)
	case Found:
		m.found(tx, a)
	case Boot:
		if a.Ask != 0 && !m.answered(tx, a) {
			return nil, refused(staleAsk)
		}
		m.boot(tx, a)
		if a.Order != nil {
			m.reorder(tx, BootOrder{Computer: a.Computer, Entries: a.Order})
		}
		if a.Ask != 0 {
			m.letStart(tx, now, a.Computer)
		}
	case BootOrder:
		m.reorder(tx, a)
	case Media:
		if !m.attach(tx, a) {
			return nil, invalid
		}
	case Cable:
		if !m.unplug(tx, a) {
			return nil, invalid
		}
	case Stage:
		if !m.stage(tx, a) {
			return nil, invalid
		}
	case Fault:
		if a.Name == FaultPostHang {
			m.hang(tx, now, a)
			break
		}
		if a.Name == FaultAbsent {
			m.pull(tx, a.Target, a.Clear)
			break
		}
		tx.set(Faulted(a.Target, a.Name), cell{v: Value{Text: a.Arg, Validity: Valid}, gone: a.Clear})
	case Reseat:
		m.reseat(tx, a.Component)
	case Replace:
		m.replace(tx, a)
	case SetSignal:
		m.hold(tx, a)
	case Freeze:
		tx.put(Held(a.Quantity), tx.text(Quantity(a.Quantity)))
	case Offset:
		tx.put(Biased(a.Quantity), a.By)
	case SetInput:
		tx.put(Input(a.Quantity), a.Text)
	case Link:
		tx.put(Region(a.Component, LinkSet), strconv.Itoa(a.Width))
	case Misseat:
		tx.put(Faulted(a.Component, FaultMisseat), "")
	case Condition:
		m.condition(tx, a)
	case OS:
		tx.put(Region(a.Computer, OSResponse), osText(a.Response, a.Delay))
	case ConsoleWrite:
		if m.backed[a.Computer] != nil {
			return nil, refused(guestConsole)
		}
		if !m.running(a.Computer) {
			return nil, refused("not-running")
		}
		tx.wrote = a
	case GuestOff:
		r = m.guestOff(tx, now, a)
		tx.cause = Command{From: c.From, Act: Power{Computer: a.Computer, Op: Off}}
	case GuestClock:
		r = m.guestClock(tx, now, a)
	case GuestReset:
		r = m.guestReset(tx, now, a.Computer)
		tx.cause = Command{From: c.From, Act: Reset{Target: a.Computer, Class: HostReset}}
	case GuestOrder:
		r = m.guestOrder(tx, a)
	case GuestBoot:
		r = m.guestBoot(tx, now, a)
		tx.cause = Command{From: c.From, Act: Progress{Computer: a.Computer, State: tx.text(Region(a.Computer, BootProgress))}}
	}
	if r.Outcome != "" {
		return nil, r
	}
	m.relink(tx)
	return tx, Result{Outcome: Applied}
}

// gate checks a command's shape and whether its source may make it; ok says it may.
func (m *Core) gate(c Command) (r Result, ok bool) {
	hw := m.hw
	var computer, own, seats, guest string
	var start, through uint64
	var lingers bool
	var found string
	var flash []string
	var pend bool
	switch a := c.Act.(type) {
	case Feed:
		if !hw.Power.Sources[a.Feed].External {
			return invalid, false
		}
	case Power:
		_, known := hw.Computers[a.Computer]
		_, hosted := m.hosts[a.Computer]
		graceful := a.Op == Shutdown || a.Op == Restart
		ops := []PowerOp{On, Off, Button, ButtonHold, Shutdown, Restart, NMI}
		if !known || !slices.Contains(ops, a.Op) || graceful && !hosted {
			return invalid, false
		}
		computer = a.Computer
	case Boot:
		_, known := hw.Computers[a.Computer]
		if !known || !savable(a.Target) || !savable(a.Mode) || !savable(a.Next) || slices.Contains(a.Order, "") ||
			!savable(entries(a.Order)) {
			return invalid, false
		}
		if a.Ask != 0 && c.From.Kind != Controller {
			return invalid, false
		}
		computer = a.Computer
	case BootOrder:
		_, known := hw.Computers[a.Computer]
		if !known || slices.Contains(a.Entries, "") || !savable(entries(a.Entries)) {
			return invalid, false
		}
		computer = a.Computer
	case Media:
		_, known := hw.Computers[a.Computer]
		if !known || a.Slot == "" || !savable(Attached(a.Computer, a.Slot).String()) || !savable(a.Image) {
			return invalid, false
		}
		computer = a.Computer
	case Cable:
		_, known := hw.Computers[a.Computer]
		if !known || a.Port == "" || !savable(Unplugged(a.Computer, a.Port).String()) {
			return invalid, false
		}
	case Stage:
		_, known := hw.Computers[a.Computer]
		if !known || len(a.Settings) == 0 {
			return invalid, false
		}
		for name, v := range a.Settings {
			if name == "" || Staged(a.Computer, name).Class() == 0 || Setting(a.Computer, name).Class() == 0 ||
				!savable(v) || !stagedText(name, v) {
				return invalid, false
			}
		}
		computer = a.Computer
	case Reset:
		if _, wired := hw.Wiring[a.Target]; a.Class == ControllerReset && wired {
			own = a.Target
			break
		}
		_, known := hw.Computers[a.Target]
		if !known || !slices.Contains(resets, a.Class) {
			return invalid, false
		}
		computer = a.Target
	case WriteSlot:
		part, known := hw.Components[a.Component]
		if !known || !slices.Contains(part.Firmware, a.Firmware) || a.Version == "" || !savable(a.Version) ||
			a.Slot != Active && a.Slot != Pending {
			return invalid, false
		}
		flash, pend = []string{a.Component}, a.Slot == Pending
	case Flash:
		if len(a.Images) == 0 || c.From.Kind == Operator {
			return invalid, false
		}
		for i, im := range a.Images {
			part, known := hw.Components[im.Component]
			if !known || !slices.Contains(part.Firmware, im.Firmware) || im.Version == "" || !savable(im.Version) ||
				im.For < 0 || im.For > platform.MaxApply || slices.ContainsFunc(a.Images[:i], func(o FlashImage) bool {
				return o.Component == im.Component && o.Firmware == im.Firmware
			}) {
				return invalid, false
			}
			flash = append(flash, im.Component)
		}
		pend = true
	case Found:
		part, known := hw.Components[a.Component]
		if !known || !slices.Contains(part.Firmware, a.Firmware) || a.Valid == (a.Version == "") || !savable(a.Version) ||
			c.From.Kind != Controller {
			return invalid, false
		}
		found = a.Component
	case Fault:
		switch h, hosted := m.hosts[a.Target]; {
		case a.Name == FaultPostHang:
			if !hosted || len(h.Post) == 0 || !a.Clear && (a.Arg == h.Complete || !slices.ContainsFunc(h.Post,
				func(s Step) bool { return s.State == a.Arg })) {
				return invalid, false
			}
		case a.Name == FaultApplyFails:
			if !hosted || len(h.Failures) == 0 || a.Clear && a.Arg != "" || !a.Clear && !slices.Contains(h.Failures, a.Arg) {
				return invalid, false
			}
		case slices.Contains(HostFaults, a.Name):
			if !hosted || len(h.Post) == 0 || a.Arg != "" || a.Name == FaultNoBoot && h.NoBoot == "" {
				return invalid, false
			}
		case a.Name != FaultAbsent || a.Arg != "":
			return invalid, false
		default:
			if _, known := hw.Components[a.Target]; !known {
				return invalid, false
			}
		}
	case Reseat:
		if _, known := hw.Components[a.Component]; !known {
			return invalid, false
		}
	case Replace:
		// A part whose serial nothing binds would be replaced to no effect anyone could see.
		_, bound := m.head.Value(Serial(a.Component))
		if _, known := hw.Components[a.Component]; !known || !bound || a.Serial == "" || !savable(a.Serial) {
			return invalid, false
		}
	case SetSignal:
		if _, known := m.sigIx[a.Quantity]; !known || a.Text != "" && !m.graph.Takes(a.Quantity, a.Text) {
			return invalid, false
		}
	case Freeze:
		// A signal never read has no reading to keep.
		if _, known := m.sigIx[a.Quantity]; !known || !m.graph.Takes(a.Quantity, m.head.text(Quantity(a.Quantity))) {
			return invalid, false
		}
	case Offset:
		if !m.graph.Shifts(a.Quantity, a.By, m.head.text(Input(a.Quantity))) {
			return invalid, false
		}
	case SetInput:
		by := m.head.text(Biased(a.Quantity))
		if _, input := m.pl.held[Input(a.Quantity)]; !input || !m.graph.Takes(a.Quantity, a.Text) ||
			by != "" && !m.graph.Shifts(a.Quantity, by, a.Text) {
			return invalid, false
		}
	case Link:
		if l, ok := m.pl.links[a.Component]; !ok || a.Width < 0 || a.Width > l.width {
			return invalid, false
		}
		seats = a.Component
	case Misseat:
		if !m.misseats(a.Component) {
			return invalid, false
		}
		seats = a.Component
	case Condition:
		if _, known := hw.Components[a.Component]; !known || !slices.Contains(Healths, a.Health) {
			return invalid, false
		}
	case OS:
		if _, hosted := m.hosts[a.Computer]; !hosted || !slices.Contains(Responses(),
			a.Response) || a.Delay < 0 || (a.Response == OSDelays) != (a.Delay > 0) {
			return invalid, false
		}
	case ConsoleWrite:
		if _, known := hw.Computers[a.Computer]; !known || a.Text == "" || !savable(a.Text) {
			return invalid, false
		}
	case GuestOff:
		if _, known := hw.Computers[a.Computer]; !known {
			return invalid, false
		}
		guest, start, through = a.Computer, a.Start, a.Resets
	case GuestReset:
		if _, known := hw.Computers[a.Computer]; !known {
			return invalid, false
		}
		guest, start, through = a.Computer, a.Start, a.Resets
	case GuestClock:
		b, known := m.backed[a.Computer]
		if _, hosted := hw.Computers[a.Computer]; !hosted {
			return invalid, false
		}
		guest, start = a.Computer, a.Start
		if known { // a reset leaves the RTC as it is, and what was said of it
			through = b.resets
		}
	case GuestBoot:
		if _, known := hw.Computers[a.Computer]; !known {
			return invalid, false
		}
		guest, start, through = a.Computer, a.Start, a.Resets
	case GuestOrder:
		_, known := hw.Computers[a.Computer]
		if !known || !stagedText(BootEntries, a.Entries) {
			return invalid, false
		}
		guest, start, lingers = a.Computer, a.Start, true
	case GuestWrote:
		if _, known := hw.Computers[a.Computer]; !known || a.Text == "" {
			return invalid, false
		}
		guest, start, lingers = a.Computer, a.Start, true
	default:
		return invalid, false
	}
	if guest != "" {
		return m.heard(c.From, guest, start, through, lingers)
	}
	switch c.From.Kind {
	case Operator:
		// A part off the bus has no link to set and no seat to sit badly in.
		if _, out := m.head.Value(Faulted(seats, FaultAbsent)); seats != "" && out {
			return refused(FaultAbsent), false
		}
		return r, true
	case Controller:
		w, wired := hw.Wiring[c.From.ID]
		switch {
		case !wired:
			return Result{Outcome: Unreachable}, false
		case m.head.text(UnitPower) == ACOff:
			// A controller with no AC is dark: nothing it was asked before the loss may land after it.
			return Result{Outcome: Refused, Constraint: ACOff}, false
		case found != "":
			if !flashes(w, found) {
				return Result{Outcome: Unreachable}, false
			}
		case own != "":
			if c.From.ID != own {
				return Result{Outcome: Unreachable}, false
			}
		case flash != nil:
			for _, part := range flash {
				if !flashes(w, part) {
					return Result{Outcome: Unreachable}, false
				}
			}
			if !pend {
				return Result{Outcome: Refused, Constraint: "active-slot"}, false
			}
		case computer == "" || w.Power != computer:
			return Result{Outcome: Unreachable}, false
		}
		return r, true
	case Computer:
		return Result{Outcome: Unreachable}, false
	}
	return invalid, false
}

// PartOf says whether part is one of the computer's: seated below it, or flashed for it alone.
func (m *Core) PartOf(computer, part string) bool {
	return slices.Contains(m.reach(computer, ""), part)
}

// flashes says whether a controller's wiring lets it write the part's firmware.
func flashes(w platform.Wiring, part string) bool {
	return slices.ContainsFunc(w.Flash, func(p string) bool { ok, _ := path.Match(p, part); return ok })
}

// heard is whether the machine takes the word of a computer's guest from from: only that computer's own source says it, and
// only of the start that runs and as of the last reset that the machine ordered of it, for a computer whose host a backend
// runs. A word that lingers is the console's text, which is told in the order it was written and so is in its place whatever
// start it is of: it is taken of any start the computer has had.
func (m *Core) heard(from Source, computer string, start, resets uint64, lingers bool) (Result, bool) {
	a, backed := m.backed[computer]
	switch {
	case !backed || from != Source{Kind: Computer, ID: computer}:
		return Result{Outcome: Unreachable}, false
	case start == 0 || start > a.last, !lingers && (start != a.last || resets != a.resets || !a.running):
		return refused(staleStart), false
	}
	return Result{}, true
}

// wrote is the guest's text reaching its computer's console, which is no step of the machine: no view, event or hook sees it.
func (m *Core) wrote(c Command, w GuestWrote) Result {
	if r, ok := m.gate(c); !ok {
		return r
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.outputs[w.Computer].write(w.Text)
	return Result{Outcome: Applied}
}

// feed switches the node's AC. Without AC nothing has power, whatever a part's chart says, and no transition
// survives; AC coming back is an AC cycle to every part.
func (m *Core) feed(tx *txn, a Feed) {
	switch node := tx.text(UnitPower); {
	case !a.On && node != ACOff:
		tx.put(UnitPower, ACOff)
		m.undergo(tx, "", lost...)
		m.interrupt(tx, m.pl.parts)
		tx.sched = nil
		tx.unread = slices.Collect(maps.Keys(m.hw.Computers))
		m.fanOut(tx, "", "ac-loss")
		for _, k := range m.pl.regions[:len(m.pl.regions)-1] {
			if _, ok := m.pl.boots[k]; ok {
				m.progress(tx, k.Owner(), BootNone, tx.at)
			} else {
				tx.put(k, PowerOff)
			}
		}
		// The loop above takes the power of a computer whose chart does not take the loss too.
		for id := range m.hw.Computers {
			m.runners[id].kill(tx, id)
		}
	case a.On && node == ACOff:
		tx.put(UnitPower, Standby)
		m.undergo(tx, "", "ac-restore", string(ACCycle))
		m.fanOut(tx, "", "ac-restore")
		m.follow(tx)
		m.realise(tx, m.pl.parts, string(ACCycle))
		m.supply(tx, m.pl.parts)
	}
}

// supply counts that each of parts which is there got its own power back.
func (m *Core) supply(tx *txn, parts []string) {
	for _, p := range parts {
		k := Region(p, Supplies)
		if _, held := m.pl.held[k]; !held {
			continue
		}
		if _, out := tx.get(Faulted(p, FaultAbsent)); out || tx.text(UnitPower) == ACOff {
			continue
		}
		n, _ := strconv.ParseUint(tx.text(k), 10, 64)
		tx.put(k, strconv.FormatUint(n+1, 10))
	}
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

func (tx *txn) busy(computer string) bool {
	return slices.ContainsFunc(tx.sched, func(p pending) bool {
		return p.Target == computer && slices.Contains(requestWords, p.Event)
	})
}

func (m *Core) power(tx *txn, now time.Time, a Power, physical bool) Result {
	key := Region(a.Computer, PowerRegion)
	switch {
	case a.Op == NMI:
		m.runners[a.Computer].nmi(tx, a.Computer)
		return Result{}
	case tx.busy(a.Computer):
		return refuse(physical, InTransition)
	case a.Op == Shutdown || a.Op == Restart:
		m.runners[a.Computer].press(tx, now, a)
		return Result{}
	}
	op := a.Op
	if op == Button || op == ButtonHold {
		switch _, hosted := m.hosts[a.Computer]; {
		case tx.text(key) != PowerOn:
			op = On
		case op == Button && hosted:
			m.runners[a.Computer].press(tx, now, Power{Computer: a.Computer, Op: Shutdown})
			return Result{}
		default:
			op = Off
		}
	}
	if op == On && tx.text(key) == PowerOn || op == Off && tx.text(key) == PowerOff {
		return Result{}
	}
	ev := "power-off"
	if op == On {
		ev = "power-on"
		if tx.text(UnitPower) == Standby {
			tx.put(UnitPower, Main)
		}
	}
	if !m.allows(tx, a.Computer, ev) {
		return refuse(physical, a.Computer+"."+ev)
	}
	if op == On && tx.text(UnitPower) == ACOff {
		return refuse(physical, "ac-off")
	}
	if c := m.constrained(tx, ev); c != "" {
		return refuse(physical, c)
	}
	m.turn(tx, now, a.Computer, ev)
	return Result{}
}

// turn begins the power request ev of a computer, and ends it too where the platform gives it no time.
func (m *Core) turn(tx *txn, now time.Time, computer, ev string) {
	d, through := m.delays[computer].Off, PoweringOff
	if ev == "power-on" {
		d, through = m.delays[computer].On, PoweringOn
	}
	if d <= 0 {
		m.end(tx, now, computer, ev)
		return
	}
	tx.put(Region(computer, PowerRegion), through)
	tx.quiet(computer)
	tx.sched = append(tx.sched, pending{Due: now.Add(d), Target: computer, Event: ev})
}

// reset resets a computer. While the computer is down for a cycle its parts follow its power. An operator's AC
// cycle is physical: it takes no guard, and it ends a transition in progress, which a computer in the middle of
// a reset comes back from and one in the middle of a power request does not.
func (m *Core) reset(tx *txn, now time.Time, a Reset, physical bool) Result {
	key, ev := Region(a.Target, PowerRegion), string(a.Class)
	on := tx.text(key) == PowerOn
	if i := slices.IndexFunc(tx.sched, func(p pending) bool {
		return p.Target == a.Target && slices.Contains(requestWords, p.Event)
	}); i >= 0 {
		if !physical {
			return refused(InTransition)
		}
		on = slices.Contains(resets, ResetClass(tx.sched[i].Event))
		tx.sched = slices.Delete(tx.sched, i, i+1)
	}
	var constraint string
	if !physical {
		constraint = m.constrained(tx, ev)
	}
	switch {
	case !on && a.Class != ACCycle:
		return Result{}
	case tx.text(UnitPower) == ACOff:
		return refuse(physical, "ac-off")
	case !physical && !m.allows(tx, a.Target, ev):
		return refused(a.Target + "." + ev)
	case constraint != "":
		return refused(constraint)
	}
	m.resetting(tx, a)
	switch d := m.delays[a.Target].Resets[a.Class]; {
	case !on:
		m.follow(tx)
	case d > 0:
		if _, held := tx.holding(a.Target); held { // no BIOS waits through a reset that takes time: the POST after it holds anew
			tx.sched = slices.DeleteFunc(tx.sched, func(p pending) bool { return p.Target == a.Target && p.Event == evAsk })
		}
		tx.sched = append(tx.sched, pending{Due: now.Add(d), Target: a.Target, Event: ev})
	default:
		m.end(tx, now, a.Target, ev)
	}
	return Result{}
}

// resetting is what a reset does to a computer and its parts as it begins, whoever began it.
func (m *Core) resetting(tx *txn, a Reset) {
	ev := string(a.Class)
	if a.Class == ACCycle {
		m.undergo(tx, "", append(slices.Clone(lost), "ac-restore", string(ACCycle))...)
		m.supply(tx, m.pl.parts)
	}
	if a.Class != HostReset && tx.text(Region(a.Target, PowerRegion)) != PowerOff {
		m.effect(tx, a.Target, "power-off")
		m.fanOut(tx, a.Target, "power-off")
	}
	m.effect(tx, a.Target, ev)
	m.fanOut(tx, a.Target, ev)
	reached := m.reach(a.Target, ev)
	if a.Class == ACCycle {
		m.interrupt(tx, reached)
	}
	m.realise(tx, reached, ev)
}

// guestOff is a guest turning itself off: it is off already, so no guard or constraint keeps the computer on. One in a
// transition is left to what ends it, which resets the host or takes its power.
func (m *Core) guestOff(tx *txn, now time.Time, a GuestOff) Result {
	if tx.busy(a.Computer) {
		return refused(InTransition)
	}
	note := noteLeave
	if a.Lost {
		note = noteForget
	}
	tx.give(a.Computer, note)
	m.turn(tx, now, a.Computer, "power-off")
	return Result{}
}

// guestReset is a guest resetting itself: the reset has happened, so none of its guards or time apply, and the POST begins
// at once, or once its BIOS has asked, which the end of the hold resets the guest for. One in a hold is the hold's.
func (m *Core) guestReset(tx *txn, now time.Time, computer string) Result {
	if tx.busy(computer) {
		return refused(InTransition)
	}
	if _, held := tx.holding(computer); held {
		return Result{}
	}
	if m.bios[computer] != nil {
		tx.give(computer, noteForget)
	} else {
		tx.give(computer, noteReboot)
	}
	if _, armed := tx.get(Faulted(computer, FaultPostHang)); armed { // a pause given to the last boot may stop the new one
		tx.give(computer, backend.Resume)
	}
	m.resetting(tx, Reset{Target: computer, Class: HostReset})
	if !m.holdFor(tx, now, computer) {
		m.post(tx, now, computer)
	}
	return Result{}
}

// guestOrder is a guest's firmware telling the order it has, which is the machine's order unless one was written since the
// one the guest was given.
func (m *Core) guestOrder(tx *txn, a GuestOrder) Result {
	c := a.Computer
	if a.Written != m.backed[c].written || m.ordered[c] {
		return refused("order-written")
	}
	var es []string
	_ = json.Unmarshal([]byte(a.Entries), &es)
	tx.put(Region(c, BootEntries), entries(es))
	tx.cause = Command{From: Source{Kind: Computer, ID: c}, Act: BootOrder{Computer: c, Entries: es}}
	return Result{}
}

func (m *Core) allows(tx *txn, part, ev string) bool {
	g, ok := m.pl.guards[part][ev]
	if !ok {
		return true
	}
	v, ok := tx.get(g.key)
	return ok && v.Validity == Valid && (v.Text == g.text) == g.equal
}

// end ends, at at, the request or reset ev of a computer, which the computer and its children go through as a power
// change, and which starts its POST unless it leaves the computer off.
func (m *Core) end(tx *txn, at time.Time, computer, ev string) {
	key := Region(computer, PowerRegion)
	switch ev {
	case "power-off":
		tx.ending = computer
		m.effect(tx, computer, ev)
		tx.ending = ""
		m.fanOut(tx, computer, ev)
	case string(HostReset):
		if _, held := tx.holding(computer); !held { // the BIOS has not let the host start, which a reset leaves so
			m.restarts(tx, at, computer)
		}
		return
	default:
		m.undergo(tx, computer, "power-on")
		tx.put(key, PowerOn)
		m.fanOut(tx, computer, "power-on")
		m.starts(tx, at, computer)
	}
	m.follow(tx)
}

// follow puts the node on main while any computer is not off or has a transition pending, and on standby
// otherwise.
func (m *Core) follow(tx *txn) {
	node := tx.text(UnitPower)
	if node == ACOff {
		return
	}
	next := Standby
	for id := range m.hw.Computers {
		if tx.text(Region(id, PowerRegion)) != PowerOff || tx.busy(id) {
			next = Main
		}
	}
	if next != node {
		tx.put(UnitPower, next)
	}
}

func (m *Core) fanOut(tx *txn, part, ev string) {
	for _, k := range m.pl.kids[part] {
		m.deliver(tx, k, ev)
	}
}

// deliver gives a part the event its parent sends: the part ignores it, or takes it as it is or as another event,
// unless its guard on that event fails, and then passes it on to its children. An ignoring or guarded part
// stops the event below it.
func (m *Core) deliver(tx *txn, part, ev string) {
	act, ok := m.hw.Statechart[part].ParentEvents[ev]
	if !ok {
		return
	}
	if act != propagateWord {
		ev = act
	}
	if !m.allows(tx, part, ev) {
		return
	}
	m.effect(tx, part, ev)
	m.fanOut(tx, part, ev)
}

func (m *Core) effect(tx *txn, part, ev string) {
	for _, p := range append([]string{part}, m.riders(nil, part)...) {
		m.undergo(tx, p, ev)
		if ev == "standby" {
			m.undergo(tx, p, "power-off") // the part's main power is gone
		}
	}
	pk, bk := Region(part, PowerRegion), Region(part, BootProgress)
	_, hasPower := tx.get(pk)
	_, hasBoot := tx.get(bk)
	switch ev {
	case "ac-loss", "power-off", "standby", "dc-cycle", "ac-cycle":
		// A part that loses its power ends its apply. No chart takes a controller's this way: it is on standby power.
		m.interrupt(tx, []string{part})
		if r, computer := m.runners[part]; computer {
			r.kill(tx, part)
		}
	}
	switch ev {
	case "ac-loss", "power-off", "standby":
		if hasPower {
			tx.put(pk, PowerOff)
		}
		fallthrough
	case "host-reset", "dc-cycle", "ac-cycle":
		if hasBoot {
			m.progress(tx, part, BootNone, tx.at)
		}
		hold, held := tx.holding(part)
		tx.quiet(part)
		if held && ev == "host-reset" { // a reset is no loss of power: the host still waits for its BIOS
			tx.sched = append(tx.sched, hold)
		}
		if _, computer := m.hw.Computers[part]; computer {
			n, _ := strconv.ParseUint(tx.text(Region(part, Resets)), 10, 64)
			tx.put(Region(part, Resets), strconv.FormatUint(n+1, 10))
		}
		tx.unread = append(tx.unread, part)
	case "power-on":
		if hasPower {
			tx.put(pk, PowerOn)
			if _, computer := m.runners[part]; computer {
				m.starts(tx, tx.at, part)
			}
		}
	}
}

// reseat pulls a part and puts it back, and with it every part it carries that did not go out on its own: each is on
// the bus again, or, under a part that is out, back on it and out with it. Each has been without power, which
// realises its pending images that an AC cycle realises, and trains its link at the width it was set to train at.
// Without power, which a part under one that is out has none of, the part is seated well; with power it is seated as
// the platform says.
func (m *Core) reseat(tx *txn, part string) {
	seated, in := m.putBack(tx, part)
	for _, p := range seated {
		m.undergo(tx, p, "reseat")
		if l, ok := m.pl.links[p]; ok {
			tx.put(Region(p, LinkSet), strconv.Itoa(l.width))
		}
	}
	m.interrupt(tx, seated)
	m.realise(tx, seated, string(ACCycle))
	if in {
		m.supply(tx, seated)
	}
	outcome := platform.ReseatClears
	if o := m.hw.Faults.PoweredReseat; o != "" && in && m.powered(tx, part) {
		outcome = o
	}
	if outcome == platform.ReseatUnchanged {
		return
	}
	for _, p := range seated {
		tx.unmark(p, FaultMisseat)
	}
	if outcome == platform.ReseatMisseats && m.misseats(part) {
		tx.put(Faulted(part, FaultMisseat), "")
	}
}

// replace puts a new part in place of one: reseated, with its serial, and with no fault the old one had standing, on
// its seating, its health or its signals.
func (m *Core) replace(tx *txn, a Replace) {
	m.discard(tx, a.Component)
	m.reseat(tx, a.Component)
	tx.put(Serial(a.Component), a.Serial)
	tx.unmark(a.Component, FaultMisseat)
	for _, k := range []Key{Region(a.Component, HealthRegion), Region(a.Component, KeptHealth)} {
		if _, ok := tx.get(k); ok {
			tx.put(k, HealthOK)
		}
	}
	for _, id := range m.order {
		if strings.HasPrefix(id, a.Component+".") {
			for _, k := range []Key{Held(id), Biased(id)} {
				if _, ok := tx.get(k); ok {
					tx.drop(k)
				}
			}
		}
	}
}

// pull takes a part out, and with it every part it carries that is not out already, marked out by it; or puts it back.
func (m *Core) pull(tx *txn, part string, back bool) {
	if back {
		_, out := tx.get(Faulted(part, FaultAbsent))
		if seated, in := m.putBack(tx, part); out && in {
			m.supply(tx, seated)
		}
		return
	}
	for _, p := range m.seated(nil, part) {
		if _, out := tx.get(Faulted(p, FaultAbsent)); !out || p == part {
			by := part
			if p == part {
				by = ""
			}
			tx.set(Faulted(p, FaultAbsent), cell{v: Value{Text: by, Validity: Valid}})
		}
	}
}

// putBack puts a part back, and with it every part it carries that went out with a part above it; a part taken out on
// its own stays out, with what it carries. Under a part that is out, those it puts back stay out, marked out by the
// nearest part out above them, and come back with it. It says which parts it put back, the part first, and whether
// they are in.
func (m *Core) putBack(tx *txn, part string) ([]string, bool) {
	by := m.outAbove(tx, part)
	mark := func(p string) {
		if by == "" {
			tx.unmark(p, FaultAbsent)
		} else {
			tx.set(Faulted(p, FaultAbsent), cell{v: Value{Text: by, Validity: Valid}})
		}
	}
	mark(part)
	back := []string{part}
	for _, p := range m.seated(nil, part)[1:] {
		if !slices.Contains(back, m.hw.Components[p].Board) {
			continue
		}
		if v, out := tx.get(Faulted(p, FaultAbsent)); out && v.Text == "" {
			continue
		}
		mark(p)
		back = append(back, p)
	}
	return back, by == ""
}

// carriedBy says whether board carries part, at any depth.
func (m *Core) carriedBy(part, board string) bool {
	for b := m.hw.Components[part].Board; b != ""; b = m.hw.Components[b].Board {
		if b == board {
			return true
		}
	}
	return false
}

// outAbove is the nearest part carrying part, at any depth, that is out; "" when none is.
func (m *Core) outAbove(tx *txn, part string) string {
	for b := m.hw.Components[part].Board; b != ""; b = m.hw.Components[b].Board {
		if _, out := tx.get(Faulted(b, FaultAbsent)); out {
			return b
		}
	}
	return ""
}

// misseats says whether a misseat of part shows anywhere: it or a part it carries has a link.
func (m *Core) misseats(part string) bool {
	_, known := m.hw.Components[part]
	return known && slices.ContainsFunc(m.seated(nil, part), func(p string) bool { _, ok := m.pl.links[p]; return ok })
}

// powered says whether a part has power: its own power region's, else that of the nearest part carrying it that has
// one, else its host's, any computer's.
func (m *Core) powered(tx *txn, part string) bool {
	for p := part; p != ""; p = m.hw.Components[p].Board {
		if v, ok := tx.get(Region(p, PowerRegion)); ok {
			return v.Text == PowerOn
		}
	}
	for c := range m.hw.Computers {
		if tx.text(Region(c, PowerRegion)) == PowerOn {
			return true
		}
	}
	return false
}

// riders is every part part carries, at any depth, that has no chart of its own and so goes through what its board does.
func (m *Core) riders(out []string, part string) []string {
	for _, p := range m.pl.carries[part] {
		if _, charted := m.hw.Statechart[p]; !charted {
			out = m.riders(append(out, p), p)
		}
	}
	return out
}

// seated is part and every part it carries, at any depth.
func (m *Core) seated(out []string, part string) []string {
	out = append(out, part)
	for _, p := range m.pl.carries[part] {
		out = m.seated(out, p)
	}
	return out
}

// shown is the width a part's link shows, as get reads the state: the width it is set to train at, capped by the
// faults standing on it: none while it or a part carrying it is out, and its width seated badly while it or a part
// carrying it sits badly.
func (m *Core) shown(get func(Key) (Value, bool), part string) string {
	l := m.pl.links[part]
	v, _ := get(Region(part, LinkSet))
	w, _ := strconv.Atoi(v.Text)
	for p := part; p != ""; p = m.hw.Components[p].Board {
		if _, out := get(Faulted(p, FaultAbsent)); out {
			return "0"
		}
		if _, bad := get(Faulted(p, FaultMisseat)); bad {
			w = min(w, l.misseated)
		}
	}
	return strconv.Itoa(w)
}

// relink shows each link at the width its set width and its faults give it.
func (m *Core) relink(tx *txn) {
	for _, id := range m.pl.parts {
		if _, ok := m.pl.links[id]; !ok {
			continue
		}
		k := Region(id, LinkWidth)
		if w := m.shown(tx.get, id); tx.text(k) != w {
			tx.put(k, w)
		}
	}
}

// condition gives a part the health a condition gives it, which the health kept takes where it is worse; one ended
// leaves the health kept as it was.
func (m *Core) condition(tx *txn, a Condition) {
	tx.put(Region(a.Component, HealthRegion), a.Health)
	kept := Region(a.Component, KeptHealth)
	was := HealthOK
	if v, ok := tx.get(kept); ok {
		was = v.Text
	}
	if slices.Index(Healths, a.Health) > slices.Index(Healths, was) {
		tx.put(kept, a.Health)
	}
}

// heal ends, for each part an event reaches, its condition where the platform says the event ends one, and then returns
// its health kept to its health where the platform says the event does that.
func (m *Core) heal(tx *txn, part string, evs []string) {
	f := m.hw.Faults
	ends := slices.ContainsFunc(evs, func(ev string) bool { return slices.Contains(f.ConditionClearedOn, ev) })
	keeps := slices.ContainsFunc(evs, func(ev string) bool { return slices.Contains(f.KeptClearedOn, ev) })
	if !ends && !keeps {
		return
	}
	parts := m.pl.parts
	if part != "" {
		parts = []string{part}
	}
	for _, p := range parts {
		h, k := Region(p, HealthRegion), Region(p, KeptHealth)
		if v, ok := tx.get(h); ok && ends && v.Text != HealthOK {
			tx.put(h, HealthOK)
		}
		now := tx.text(h)
		if now == "" {
			now = HealthOK
		}
		if v, ok := tx.get(k); ok && keeps && v.Text != now {
			tx.put(k, now)
		}
	}
}

// hold holds a signal at a's text from now and at every tick. With no text it releases the signal to be sampled at the
// next tick: from its hold or freeze where one stands, which an offset set beneath it outlasts, and else from its
// offset.
func (m *Core) hold(tx *txn, a SetSignal) {
	k := Held(a.Quantity)
	if a.Text == "" {
		if _, ok := tx.get(k); !ok {
			k = Biased(a.Quantity)
		}
		if _, ok := tx.get(k); ok {
			tx.drop(k)
		}
		return
	}
	tx.put(k, a.Text)
	tx.put(Quantity(a.Quantity), a.Text)
}

// realiseOwn is a controller's own reset, which realises the images of its class in what it flashes. Whatever
// else a controller's restart does is the controller's.
func (m *Core) realiseOwn(tx *txn, a Reset) Result {
	controller := a.Target
	if tx.text(UnitPower) == ACOff {
		return refused("ac-off")
	}
	m.booted(tx, controller)
	for _, part := range m.pl.flashes[controller] {
		m.undergo(tx, part, string(ControllerReset))
	}
	if !a.Spares {
		m.interrupt(tx, m.pl.flashes[controller])
	}
	m.realise(tx, m.pl.flashes[controller], string(ControllerReset))
	return Result{}
}

// reach is every part a reset ev of computer reaches, whatever the part does with it: an AC cycle reaches the
// whole node, and another reset its computer's parts, charted below it or flashed by its controllers.
func (m *Core) reach(computer, ev string) []string {
	if ev == string(ACCycle) {
		return m.pl.parts
	}
	return append(m.below(nil, computer), m.pl.under[computer]...)
}

func (m *Core) realise(tx *txn, parts []string, ev string) {
	for _, part := range parts {
		for _, f := range m.hw.Components[part].Firmware {
			k := Slot(part, f, Pending)
			if pend, ok := tx.get(k); ok && fw.Realises(m.pl.slots[k], ev) {
				m.activate(tx, part, f, pend.Text)
				tx.set(k, cell{gone: true})
			}
		}
	}
}

// activate makes version the image active in a part's firmware. A version the slot did not hold empties the settings
// staged for each host whose settings the firmware holds and does not keep, and records that it did.
func (m *Core) activate(tx *txn, part, firmware, version string) {
	k := Slot(part, firmware, Active)
	if was, ok := tx.get(k); !ok || was.Text != version {
		m.emptySettings(tx, part, firmware)
	}
	tx.put(k, version)
}

// emptySettings drops the settings staged for each host whose settings the part's firmware holds and does not keep, as
// its image changes, and records that it did.
func (m *Core) emptySettings(tx *txn, part, firmware string) {
	for _, c := range slices.Sorted(maps.Keys(m.hosts)) {
		h := m.hosts[c]
		staged := tx.keys(StagedKey, c)
		if h.SettingsPart != part || h.SettingsFirmware != firmware || h.KeepSettings || len(staged) == 0 {
			continue
		}
		for _, s := range staged {
			tx.drop(s)
		}
		tx.put(Region(c, SettingsEmptied), part)
	}
}

// found takes what a part's reader found in its flash. An image that is what the slot holds, on a flash not written again,
// changes nothing.
func (m *Core) found(tx *txn, a Found) {
	k := Slot(a.Component, a.Firmware, Active)
	was, ok := tx.get(k)
	if a.Rewritten {
		m.emptySettings(tx, a.Component, a.Firmware)
	}
	switch {
	case a.Valid:
		if !ok || was.Text != a.Version || was.Validity != Valid {
			m.activate(tx, a.Component, a.Firmware, a.Version)
		}
	case !ok || was.Validity != Failed:
		m.emptySettings(tx, a.Component, a.Firmware)
		tx.set(k, cell{v: Value{Text: was.Text, Validity: Failed}})
	}
}

func (m *Core) below(out []string, part string) []string {
	for _, k := range m.pl.kids[part] {
		out = m.below(append(out, k), k)
	}
	return out
}

// flash starts writing the images of a, all of them or none: it refuses them where a part is dark or already applying
// the firmware. An image drops the pending one of its slot, which it overwrites.
func (m *Core) flash(tx *txn, now time.Time, a Flash) Result {
	for _, im := range a.Images {
		k := Slot(im.Component, im.Firmware, Applying)
		if _, dark := tx.get(Faulted(im.Component, FaultDark)); dark {
			return refused(FaultDark)
		}
		if _, held := tx.get(k); held {
			return refused(Applying)
		}
		if _, held := tx.get(Slot(im.Component, im.Firmware, Pending)); held {
			tx.drop(Slot(im.Component, im.Firmware, Pending))
		}
		if im.For <= 0 {
			m.land(tx, im.Component, im.Firmware, im.Version)
			continue
		}
		tx.put(k, im.Version)
		due := now.Add(im.For)
		if i := slices.IndexFunc(tx.sched, func(p pending) bool {
			return p.Target == im.Component && p.Event == evApplyDone
		}); i >= 0 {
			tx.sched[i].Due = later(tx.sched[i].Due, due)
		} else {
			tx.sched = append(tx.sched, pending{Due: due, Target: im.Component, Event: evApplyDone})
		}
	}
	return Result{}
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// land puts a written image where it waits for its reset, or where it is active when no reset need realise it, and
// a completed write ends the mark an interrupted one left.
func (m *Core) land(tx *txn, part, firmware, version string) {
	if m.pl.slots[Slot(part, firmware, Pending)] == fw.None {
		m.activate(tx, part, firmware, version)
	} else {
		tx.put(Slot(part, firmware, Pending), version)
	}
	tx.unmark(part, FaultFallback)
}

func (tx *txn) unmark(part, fault string) {
	if _, marked := tx.get(Faulted(part, fault)); marked {
		tx.drop(Faulted(part, fault))
	}
}

// applied ends the apply of a part: each image it holds in an applying slot lands.
func (m *Core) applied(tx *txn, part string) {
	for _, f := range m.hw.Components[part].Firmware {
		k := Slot(part, f, Applying)
		if v, ok := tx.get(k); ok {
			tx.drop(k)
			m.land(tx, part, f, v.Text)
		}
	}
}

// interrupt takes from each part the images it is applying, leaving what each firmware's rule says: the part on its
// other image and marked so, its active image reading the rule's recovery text, or the part dark. A part dark or in
// recovery is no longer marked as on its other image.
func (m *Core) interrupt(tx *txn, parts []string) {
	for _, part := range parts {
		var ended, dark, fellBack bool
		for _, f := range m.hw.Components[part].Firmware {
			k := Slot(part, f, Applying)
			if _, ok := tx.get(k); !ok {
				continue
			}
			ended = true
			tx.drop(k)
			switch r := fw.Rule(m.hw, part, f); r.Outcome() {
			case platform.Recovery:
				m.activate(tx, part, f, r.Recovery)
			case platform.Dark:
				dark = true
			default:
				fellBack = true
			}
		}
		switch {
		case !ended:
			continue
		case dark:
			tx.set(Faulted(part, FaultDark), cell{v: Value{Validity: Valid}})
			tx.unmark(part, FaultFallback)
		case fellBack:
			tx.put(Faulted(part, FaultFallback), FaultFallback)
		default:
			tx.unmark(part, FaultFallback)
		}
		tx.sched = slices.DeleteFunc(tx.sched, func(p pending) bool { return p.Target == part && p.Event == evApplyDone })
	}
}

// discard drops the apply of a part with no outcome, and what an outcome left: it is a new part.
func (m *Core) discard(tx *txn, part string) {
	for _, f := range m.hw.Components[part].Firmware {
		if _, ok := tx.get(Slot(part, f, Applying)); ok {
			tx.drop(Slot(part, f, Applying))
		}
	}
	tx.sched = slices.DeleteFunc(tx.sched, func(p pending) bool { return p.Target == part && p.Event == evApplyDone })
	tx.unmark(part, FaultDark)
	tx.unmark(part, FaultFallback)
}

// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"path"
	"slices"
	"time"

	"github.com/sineferro/tyto/machine/fw"
	"github.com/sineferro/tyto/machine/signal"
	"github.com/sineferro/tyto/platform"
)

var invalid = Result{Outcome: Invalid}

// apply runs one command: first every transition due by now, then the command, whole.
func (m *Core) apply(c Command) Result {
	now := m.clk.Now()
	m.drain(now)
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
		r = m.power(tx, now, a, c.From.Kind == Operator && a.Op == Button)
	case Reset:
		if a.Class == ControllerReset {
			r = m.realiseOwn(tx, a.Target)
		} else {
			r = m.reset(tx, now, a, c.From.Kind == Operator && a.Class == ACCycle)
		}
	case Flash:
		r = m.flash(tx, now, a)
	case WriteSlot:
		slot := a.Slot
		if m.pl.slots[Slot(a.Component, a.Firmware, slot)] == fw.None {
			slot = Active
		}
		tx.put(Slot(a.Component, a.Firmware, slot), a.Version)
	case Boot:
		m.boot(tx, a)
		if a.Order != nil {
			m.reorder(tx, BootOrder{Computer: a.Computer, Entries: a.Order})
		}
	case BootOrder:
		m.reorder(tx, a)
	case Media:
		if !m.attach(tx, a) {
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
		tx.set(Faulted(a.Target, a.Name), cell{v: Value{Validity: Valid}, gone: a.Clear})
	case Reseat:
		m.reseat(tx, a.Component)
	case Replace:
		m.discard(tx, a.Component)
		m.reseat(tx, a.Component)
		tx.put(Serial(a.Component), a.Serial)
	case SetSignal:
		m.hold(tx, a)
	case OS:
		tx.put(Region(a.Computer, OSResponse), osText(a.Response, a.Delay))
	}
	if r.Outcome != "" {
		return nil, r
	}
	return tx, Result{Outcome: Applied}
}

// gate checks a command's shape and whether its source may make it; ok says it may.
func (m *Core) gate(c Command) (r Result, ok bool) {
	hw := m.hw
	var computer, own string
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
		if !known || !slices.Contains([]PowerOp{On, Off, Button, Shutdown, Restart, NMI}, a.Op) || graceful && !hosted {
			return invalid, false
		}
		computer = a.Computer
	case Boot:
		_, known := hw.Computers[a.Computer]
		if !known || !savable(a.Target) || !savable(a.Mode) || !savable(a.Next) || slices.Contains(a.Order, "") ||
			!savable(entries(a.Order)) {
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
	case Fault:
		switch h, hosted := m.hosts[a.Target]; {
		case a.Name == FaultPostHang:
			if !hosted || len(h.Post) == 0 || !a.Clear && (a.Arg == h.Complete || !slices.ContainsFunc(h.Post,
				func(s Step) bool { return s.State == a.Arg })) {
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
		_, bound := m.head.vals[Serial(a.Component)]
		if _, known := hw.Components[a.Component]; !known || !bound || a.Serial == "" || !savable(a.Serial) {
			return invalid, false
		}
	case SetSignal:
		if _, known := m.inputs[a.Quantity]; !known || a.Text != "" && !signal.Number(a.Text) {
			return invalid, false
		}
	case OS:
		if _, hosted := m.hosts[a.Computer]; !hosted || !slices.Contains(Responses(),
			a.Response) || a.Delay < 0 || (a.Response == OSDelays) != (a.Delay > 0) {
			return invalid, false
		}
	default:
		return invalid, false
	}
	switch c.From.Kind {
	case Operator:
		return r, true
	case Controller:
		w, wired := hw.Wiring[c.From.ID]
		switch {
		case !wired:
			return Result{Outcome: Unreachable}, false
		case m.head.vals[UnitPower].Text == ACOff:
			// A controller with no AC is dark: nothing it was asked before the loss may land after it.
			return Result{Outcome: Refused, Constraint: ACOff}, false
		case own != "":
			if c.From.ID != own {
				return Result{Outcome: Unreachable}, false
			}
		case flash != nil:
			for _, part := range flash {
				if !slices.ContainsFunc(w.Flash, func(p string) bool { ok, _ := path.Match(p, part); return ok }) {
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

// feed switches the node's AC. Without AC nothing has power, whatever a part's chart says, and no transition
// survives; AC coming back is an AC cycle to every part.
func (m *Core) feed(tx *txn, a Feed) {
	switch node := tx.text(UnitPower); {
	case !a.On && node != ACOff:
		tx.put(UnitPower, ACOff)
		m.interrupt(tx, m.pl.parts)
		tx.sched = nil
		m.fanOut(tx, "", "ac-loss")
		for _, k := range m.pl.regions[:len(m.pl.regions)-1] {
			if _, ok := m.pl.boots[k]; ok {
				progress(tx, k.Owner(), BootNone, tx.at)
			} else {
				tx.put(k, PowerOff)
			}
		}
	case a.On && node == ACOff:
		tx.put(UnitPower, Standby)
		m.fanOut(tx, "", "ac-restore")
		m.follow(tx)
		m.realise(tx, m.pl.parts, string(ACCycle))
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
		return Result{}
	case tx.busy(a.Computer):
		return refuse(physical, "transition")
	case a.Op == Shutdown || a.Op == Restart:
		m.ask(tx, now, a)
		return Result{}
	}
	op := a.Op
	if op == Button {
		op = On
		if tx.text(key) == PowerOn {
			op = Off
		}
	}
	if op == On && tx.text(key) == PowerOn || op == Off && tx.text(key) == PowerOff {
		return Result{}
	}
	ev, d := "power-off", m.delays[a.Computer].Off
	if op == On {
		ev, d = "power-on", m.delays[a.Computer].On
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
	if d <= 0 {
		m.end(tx, now, a.Computer, ev)
		return Result{}
	}
	tx.put(key, PoweringOff)
	tx.quiet(a.Computer)
	if op == On {
		tx.put(key, PoweringOn)
	}
	tx.sched = append(tx.sched, pending{Due: now.Add(d), Target: a.Computer, Event: ev})
	return Result{}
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
			return refused("transition")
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
	if a.Class != HostReset && tx.text(key) != PowerOff {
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
	switch d := m.delays[a.Target].Resets[a.Class]; {
	case !on:
		m.follow(tx)
	case d > 0:
		tx.sched = append(tx.sched, pending{Due: now.Add(d), Target: a.Target, Event: ev})
	default:
		m.end(tx, now, a.Target, ev)
	}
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

// end ends, at at, the request or reset ev of a computer, which the computer's children see as a power change,
// and which starts its POST unless it leaves the computer off.
func (m *Core) end(tx *txn, at time.Time, computer, ev string) {
	key := Region(computer, PowerRegion)
	switch ev {
	case "power-off":
		m.effect(tx, computer, ev)
		m.fanOut(tx, computer, ev)
	case string(HostReset):
		m.post(tx, at, computer)
		return
	default:
		tx.put(key, PowerOn)
		m.fanOut(tx, computer, "power-on")
		m.post(tx, at, computer)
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
	pk, bk := Region(part, PowerRegion), Region(part, BootProgress)
	_, hasPower := tx.get(pk)
	_, hasBoot := tx.get(bk)
	switch ev {
	case "ac-loss", "power-off", "standby", "dc-cycle", "ac-cycle":
		// A part that loses its power ends its apply. No chart takes a controller's this way: it is on standby power.
		m.interrupt(tx, []string{part})
	}
	switch ev {
	case "ac-loss", "power-off", "standby":
		if hasPower {
			tx.put(pk, PowerOff)
		}
		fallthrough
	case "host-reset", "dc-cycle", "ac-cycle":
		if hasBoot {
			progress(tx, part, BootNone, tx.at)
		}
		tx.quiet(part)
	case "power-on":
		if hasPower {
			tx.put(pk, PowerOn)
			m.post(tx, tx.at, part)
		}
	}
}

// reseat pulls a part and puts it back: it is on the bus again, and it has been without power, which realises its
// pending images that an AC cycle realises.
func (m *Core) reseat(tx *txn, part string) {
	if _, ok := tx.get(Faulted(part, FaultAbsent)); ok {
		tx.drop(Faulted(part, FaultAbsent))
	}
	m.interrupt(tx, []string{part})
	m.realise(tx, []string{part}, string(ACCycle))
}

// hold holds a signal at a's text from now and at every tick, or releases it to be sampled at the next tick when
// the text is empty.
func (m *Core) hold(tx *txn, a SetSignal) {
	k := Faulted(a.Quantity, faultHold)
	if a.Text == "" {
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
func (m *Core) realiseOwn(tx *txn, controller string) Result {
	if tx.text(UnitPower) == ACOff {
		return refused("ac-off")
	}
	m.interrupt(tx, m.pl.flashes[controller])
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
				tx.set(Slot(part, f, Active), cell{v: pend})
				tx.set(k, cell{gone: true})
			}
		}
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
	slot := Pending
	if m.pl.slots[Slot(part, firmware, Pending)] == fw.None {
		slot = Active
	}
	tx.put(Slot(part, firmware, slot), version)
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
				tx.put(Slot(part, f, Active), r.Recovery)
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

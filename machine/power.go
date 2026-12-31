// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"cmp"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine/backend"
	"github.com/sineferro/tyto/machine/fw"
)

// Feed switches an external power feed: AC loss or restore.
type Feed struct {
	Feed string
	On   bool
}

func (a Feed) form(m *Core, _ Source) (scope, bool) {
	return scope{}, m.hw.Power.Sources[a.Feed].External
}

// do switches the feed, and with the last one that was left, or the first one back, the node's AC. Without AC nothing has
// power, whatever a part's chart says, and no transition survives; AC coming back is an AC cycle to every part that has a feed
// again. While another feed gives AC, only the parts that this one alone feeds lose their power or have it back.
func (a Feed) do(m *Core, tx *txn, _ Source) Result {
	dark := tx.text(statekey.UnitPower) == statekey.ACOff
	switch gone := dark || slices.Contains(tx.lostFeeds, a.Feed); {
	case a.On != gone:
		if a.On { // it is there already, which a hook that waits for AC takes for its return
			tx.put(statekey.UnitPower, tx.text(statekey.UnitPower))
		}
	case !a.On && !m.lastFeed(tx.lostFeeds, a.Feed):
		m.unfeed(tx, a.Feed)
	case a.On && !dark:
		m.feedAgain(tx, a.Feed)
	case !a.On:
		tx.lostFeeds = nil
		tx.put(statekey.UnitPower, statekey.ACOff)
		m.forgetVolatile(tx)
		m.undergo(tx, "", lost...)
		m.interrupt(tx, m.pl.parts)
		tx.sched = slices.DeleteFunc(tx.sched, func(p pending) bool { return p.Event != evAlarm })
		tx.unread = slices.Collect(maps.Keys(m.hw.Computers))
		m.fanOut(tx, "", "ac-loss")
		m.dead(tx, m.pl.regions[:len(m.pl.regions)-1])
		// That takes the power of a computer whose chart does not take the loss too.
		for id := range m.hw.Computers {
			m.told(tx, id, backend.Kill)
		}
		m.mains(tx, backend.Dark)
	default:
		tx.lostFeeds = slices.DeleteFunc(m.feeds(), func(f string) bool { return f == a.Feed })
		tx.put(statekey.UnitPower, statekey.Standby)
		m.mains(tx, backend.Lit)
		m.undergo(tx, "", "ac-restore", string(ACCycle))
		m.realise(tx, m.pl.parts, string(ACCycle)) // a computer that comes on with AC is to find it made
		m.fanOut(tx, "", "ac-restore")
		m.follow(tx)
		m.supply(tx, m.pl.parts)
	}
	return Result{}
}

// dead takes the power of regions, whatever the charts of their parts take, as the machine has no AC.
func (m *Core) dead(tx *txn, regions []statekey.Key) {
	for _, k := range regions {
		if _, ok := m.pl.boots[k]; ok {
			m.progress(tx, k.Owner(), statekey.BootNone, tx.at)
			continue
		}
		if _, computer := m.hw.Computers[k.Owner()]; computer && tx.text(k) != statekey.PowerOff {
			m.cut(tx, k.Owner())
			m.countReset(tx, k.Owner())
		}
		tx.put(k, statekey.PowerOff)
		tx.clear(statekey.Region(k.Owner(), statekey.Halted))
	}
}

// others are the computers but one, sorted.
func (m *Core) others(computer string) []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(m.hw.Computers)), func(id string) bool { return id == computer })
}

// takeDown takes the AC from the computers but one, which cycles it, and from what is charted below them, as the loss of the last
// feed does.
func (m *Core) takeDown(tx *txn, computer string) {
	for _, id := range m.others(computer) {
		tx.quiet(id)
		tx.unread = append(tx.unread, id)
		m.deliver(tx, id, "ac-loss")
		parts := append(m.below(nil, id), id)
		m.dead(tx, slices.DeleteFunc(slices.Clone(m.pl.regions), func(k statekey.Key) bool {
			return !slices.Contains(parts, k.Owner())
		}))
		m.told(tx, id, backend.Kill)
	}
}

// bringBack has the AC that computer's cycle took be back for the others: each stays off unless its chart starts it then.
func (m *Core) bringBack(tx *txn, computer string) {
	for _, id := range m.others(computer) {
		m.deliver(tx, id, "ac-restore")
	}
}

// noAC says whether computer has no AC: the machine has lost it, or another computer's cycle has it away for now.
func (m *Core) noAC(tx *txn, computer string) bool {
	return tx.text(statekey.UnitPower) == statekey.ACOff || slices.ContainsFunc(tx.sched, func(p pending) bool {
		return p.Event == string(ACCycle) && p.Target != computer
	})
}

// feeds are the external feeds of the hardware, sorted.
func (m *Core) feeds() []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(m.hw.Power.Sources)),
		func(f string) bool { return !m.hw.Power.Sources[f].External })
}

// lastFeed says whether every external feed but feed is one of lost.
func (m *Core) lastFeed(lost []string, feed string) bool {
	return !slices.ContainsFunc(m.feeds(), func(f string) bool { return f != feed && !slices.Contains(lost, f) })
}

// CutsAC says whether the loss of feed now would leave the machine with no AC, as it has none already where it has lost all.
func (m *Core) CutsAC(feed string) (cuts bool) {
	m.submit(func() {
		cuts = m.hw.Power.Sources[feed].External &&
			(m.head.text(statekey.UnitPower) == statekey.ACOff || m.lastFeed(m.lostFeeds, feed))
	})
	return cuts
}

// unfed says whether part has no power as the feeds of lost are. It has it from the sources that feed it, of which one that is a
// part feeds while it has power itself, or, where none does, from what it takes its power through: the part above it in its
// chart or else the board that carries it. A part that only itself is found to feed has lost nothing.
func (m *Core) unfed(lost []string, part string) bool {
	if len(lost) == 0 {
		return false
	}
	cut, seen := false, map[string]bool{}
	var fed func(part string) bool
	fed = func(part string) bool {
		if part == "" || seen[part] {
			return part == ""
		}
		if slices.Contains(lost, part) { // it sits in one that gives nothing
			cut = true
			return false
		}
		seen[part] = true
		sourced := false
		for source, parts := range m.hw.Power.Graph {
			if !slices.Contains(parts, part) {
				continue
			}
			sourced = true
			_, isPart := m.hw.Components[source]
			switch {
			case slices.Contains(lost, source):
				cut = true
			case m.hw.Power.Sources[source].External || !isPart || fed(source):
				return true
			}
		}
		if sourced {
			return false
		}
		if ch, charted := m.hw.Statechart[part]; charted {
			return fed(ch.Parent)
		}
		return fed(m.hw.Components[part].Board)
	}
	return !fed(part) && cut
}

// fedBy are the parts that have power as the feeds of with are lost and none as those of without are.
func (m *Core) fedBy(with, without []string) []string {
	return slices.DeleteFunc(slices.Clone(m.pl.parts), func(p string) bool { return m.unfed(with, p) || !m.unfed(without, p) })
}

// unfeed takes a feed that is not the last, and with it all power of the parts that no other source feeds.
func (m *Core) unfeed(tx *txn, feed string) {
	was := tx.lostFeeds
	tx.lostFeeds = slices.Sorted(slices.Values(append(slices.Clone(was), feed)))
	parts := m.fedBy(was, tx.lostFeeds)
	m.interrupt(tx, parts)
	for _, p := range parts {
		m.undergo(tx, p, lost...)
		if k := statekey.Region(p, statekey.PowerRegion); m.pl.owner[k] != "" {
			tx.put(k, statekey.PowerOff)
		}
		if k := statekey.Region(p, statekey.BootProgress); tx.text(k) != "" {
			m.progress(tx, p, statekey.BootNone, tx.at)
		}
	}
}

// feedAgain brings a feed back to a machine that has AC, which is an AC cycle to the parts that had no power without it. What is
// above them had its power all along, so it sends no power-on of its own to those that wait for one.
func (m *Core) feedAgain(tx *txn, feed string) {
	was := tx.lostFeeds
	tx.lostFeeds = slices.DeleteFunc(slices.Clone(was), func(f string) bool { return f == feed })
	parts := m.fedBy(tx.lostFeeds, was)
	for _, p := range parts {
		m.undergo(tx, p, "ac-restore", string(ACCycle))
	}
	m.realise(tx, parts, string(ACCycle))
	for _, p := range parts {
		parent := m.hw.Statechart[p].Parent
		if slices.Contains(parts, parent) { // which passes it on
			continue
		}
		m.deliver(tx, p, "ac-restore")
		if m.sendsPower(tx, parent) {
			m.deliver(tx, p, "power-on")
		}
	}
	m.supply(tx, parts)
}

// sendsPower says whether the parts charted under part have been sent a power-on that holds: it is on, or passes on that of
// what is above it.
func (m *Core) sendsPower(tx *txn, part string) bool {
	if is, held := tx.get(statekey.Region(part, statekey.PowerRegion)); held || part == "" {
		return is.Text == statekey.PowerOn
	}
	ch := m.hw.Statechart[part]
	return !m.unfed(tx.lostFeeds, part) && ch.ParentEvents["power-on"] == platform.Propagate && m.sendsPower(tx, ch.Parent)
}

// Power is a power request to a computer.
type Power struct {
	Computer string
	Op       PowerOp
}

func (a Power) form(m *Core, _ Source) (scope, bool) {
	graceful := a.Op == Shutdown || a.Op == Restart
	_, hosted := m.hosts[a.Computer]
	return scope{computer: a.Computer}, m.isComputer(a.Computer) && (!graceful || hosted) &&
		slices.Contains([]PowerOp{On, Off, Button, ButtonHold, Shutdown, Restart, NMI}, a.Op)
}

func (a Power) do(m *Core, tx *txn, from Source) Result {
	return m.power(tx, tx.at, a, from.Kind == Operator && (a.Op == Button || a.Op == ButtonHold))
}

// again says whether a asks for no more than what is under way does.
func (a Power) again(under string) bool {
	return under == "power-on" && a.Op == On || under == "power-off" && (a.Op == Off || a.Op == Shutdown)
}

// PowerOp is one power request. Shutdown and Restart ask the computer's OS, which may ignore them. A press of the power
// button turns a computer that is off on and, on one that runs, asks its OS as Shutdown does, where the computer has a
// host; one with none turns off. A hold of it turns the computer on if it is off and otherwise off at once.
type PowerOp string

const (
	On         PowerOp = "on"
	Off        PowerOp = "off"
	Button     PowerOp = "button"
	ButtonHold PowerOp = "button-hold"
	Shutdown   PowerOp = "shutdown"
	Restart    PowerOp = "restart"
	NMI        PowerOp = "nmi"
)

// Reset is a reset of one class to a computer, or to a controller for its own reset.
//
// An AC cycle takes the AC of the whole machine and returns it, at once or after the time that the class has for the computer.
// That one is on again if it was on. Every other computer goes down as at the loss of the last [Feed], and each that was on
// counts it; it is refused what needs AC meanwhile, and stays off as AC returns unless its chart starts it then.
type Reset struct {
	Target string
	Class  ResetClass
	// Forced has a DC cycle take no guard of the computer's. The power constraints hold it still.
	Forced bool `json:",omitempty"`
	// Skips has a DC cycle that the computer's guard on it alone keeps be answered as Applied, for Skipped, and do nothing. One
	// that the guard lets by is a DC cycle like any other from then on, in the history too. It is an act to do by itself.
	Skips bool `json:",omitempty"`
	// Spares has a controller's own reset leave the applies of its parts under way, where the parts carry them out themselves.
	Spares bool `json:",omitempty"`
}

func (a Reset) form(m *Core, _ Source) (scope, bool) {
	if (a.Forced || a.Skips) && a.Class != DCCycle || a.Forced && a.Skips {
		return scope{}, false
	}
	if _, wired := m.hw.Wiring[a.Target]; a.Class == ControllerReset && wired {
		return scope{own: a.Target}, true
	}
	return scope{computer: a.Target}, m.isComputer(a.Target) && slices.Contains(resets, a.Class)
}

func (a Reset) do(m *Core, tx *txn, from Source) Result {
	if a.Class == ControllerReset {
		return m.realiseOwn(tx, a)
	}
	if a.Skips { // whether it is skipped is settled here, so that nothing that puts it off or reads of it asks again
		plain := a
		plain.Skips = false
		tx.cause = Command{From: from, Act: plain}
	}
	r := m.reset(tx, tx.at, a, from.Kind == Operator && a.Class == ACCycle)
	if r.Outcome == Refused && from.Kind == Operator && a.Class == HostReset {
		return refuse(true, r.Constraint) // the reset button is pressed whatever the machine would do
	}
	return r
}

// ResetClass is a kind of reset; each firmware kind is realised by one.
type ResetClass string

const (
	HostReset       ResetClass = fw.HostReset
	DCCycle         ResetClass = fw.DCCycle
	ACCycle         ResetClass = fw.ACCycle
	ControllerReset ResetClass = fw.ControllerReset
)

// supply counts that each of parts which is there got its own power back.
func (m *Core) supply(tx *txn, parts []string) {
	for _, p := range parts {
		k := statekey.Region(p, statekey.Supplies)
		if _, held := m.pl.known[k]; !held {
			continue
		}
		if _, out := tx.get(statekey.Faulted(p, statekey.FaultAbsent)); out || tx.text(statekey.UnitPower) == statekey.ACOff ||
			m.unfed(tx.lostFeeds, p) {
			continue
		}
		n, _ := strconv.ParseUint(tx.text(k), 10, 64)
		tx.put(k, strconv.FormatUint(n+1, 10))
	}
}

func (tx *txn) busy(computer string) bool { return requestIn(tx.sched, computer) >= 0 }

// requestIn is where the power request or reset of computer is in sched, -1 where it has none.
func requestIn(sched []pending, computer string) int {
	return slices.IndexFunc(sched, func(p pending) bool {
		return p.Target == computer && slices.Contains(platform.Requests, p.Event)
	})
}

func (m *Core) power(tx *txn, now time.Time, a Power, physical bool) Result {
	key, under := statekey.Region(a.Computer, statekey.PowerRegion), ""
	if i := requestIn(tx.sched, a.Computer); i >= 0 {
		under = tx.sched[i].Event
	}
	switch {
	case a.Op == NMI:
		m.told(tx, a.Computer, backend.NMI)
		return Result{}
	case a.again(under):
		if under == "power-off" && m.computers[a.Computer].att != nil {
			tx.give(a.Computer, noteForget) // the guest may have gone down to start again
		}
		return Result{}
	case under != "" && a.Op != Off: // the power can be cut under a start and a reset
		return refuse(physical, InTransition)
	case a.Op == Shutdown || a.Op == Restart:
		m.requestOS(tx, now, a)
		return Result{}
	}
	op := a.Op
	if op == Button || op == ButtonHold {
		switch _, hosted := m.hosts[a.Computer]; {
		case tx.text(key) != statekey.PowerOn:
			op = On
		case op == Button && hosted:
			m.requestOS(tx, now, Power{Computer: a.Computer, Op: Shutdown})
			return Result{}
		default:
			op = Off
		}
	}
	switch is := tx.text(key); {
	case op == On && is == statekey.PowerOn:
		return Result{}
	case op == Off && is == statekey.PowerOff:
		if under != "" { // a cycle, which has it off for now
			tx.quiet(a.Computer)
			if under == string(ACCycle) { // AC is back, and the computer stays off
				m.mains(tx, backend.Lit)
				m.realiseChoices(tx, m.pl.parts, under)
				m.bringBack(tx, a.Computer)
			}
			m.follow(tx)
		}
		return Result{}
	}
	ev := "power-off"
	if op == On {
		ev = "power-on"
		if tx.text(statekey.UnitPower) == statekey.Standby {
			tx.put(statekey.UnitPower, statekey.Main)
		}
	}
	if !tx.forced && !m.allows(tx, a.Computer, ev) {
		return refuse(physical, a.Computer+"."+ev)
	}
	if op == On && m.noAC(tx, a.Computer) {
		return refuse(physical, "ac-off")
	}
	if c := m.constrained(tx, ev); c != "" {
		return refuse(physical, c)
	}
	if under == "power-on" { // it never came up, so nothing goes down
		m.end(tx, now, a.Computer, ev)
		return Result{}
	}
	m.turn(tx, now, a.Computer, ev)
	return Result{}
}

// turn begins the power request ev of a computer, and ends it too where the platform gives it no time.
func (m *Core) turn(tx *txn, now time.Time, computer, ev string) {
	d, through := m.delays[computer].Off, statekey.PoweringOff
	if ev == "power-on" {
		d, through = m.delays[computer].On, statekey.PoweringOn
	}
	if d <= 0 {
		m.end(tx, now, computer, ev)
		return
	}
	tx.put(statekey.Region(computer, statekey.PowerRegion), through)
	m.interrupt(tx, m.installing(tx, computer))
	tx.quiet(computer)
	tx.sched = append(tx.sched, pending{Due: now.Add(d), Target: computer, Event: ev, As: tx.as})
}

// reset resets a computer, unless a reset of the class is under way already. While the computer is down for a cycle its
// parts follow its power. An operator's AC cycle is physical: it takes no guard, and it ends a transition in progress, which
// a computer in the middle of a reset comes back from and one in the middle of a power request does not. A host reset or a DC
// cycle leaves a computer that is off so, or turns it on where the hardware says that it does, which a second one then asks for
// again. One that is forced passes the guard of that power-on as it does its own; one that can be skipped is for its own alone.
// An AC cycle takes and returns the feeds that the machine has: one that is lost stays so, and what has no power without it goes
// through nothing. The computers of a machine have one AC, so it takes the others down too, as the loss of the last feed does:
// each that was on counts the loss, none has AC until the cycle ends, and then each stays off unless its chart starts it as AC
// comes back.
func (m *Core) reset(tx *txn, now time.Time, a Reset, physical bool) Result {
	key, ev := statekey.Region(a.Target, statekey.PowerRegion), string(a.Class)
	on := tx.text(key) == statekey.PowerOn
	wakes := m.hw.Hosts[a.Target].ResetWhenOff == platform.ResetStarts && a.Class != ACCycle
	if i := requestIn(tx.sched, a.Target); i >= 0 {
		switch {
		case physical:
		case tx.sched[i].Event == ev || wakes && tx.sched[i].Event == "power-on":
			return Result{Constraint: InTransition}
		default:
			return refused(InTransition)
		}
		on = slices.Contains(resets, ResetClass(tx.sched[i].Event))
		tx.sched = slices.Delete(tx.sched, i, i+1)
	}
	var constraint string
	if !physical {
		constraint = m.constrained(tx, ev)
	}
	kept := !physical && !a.Forced && !m.allows(tx, a.Target, ev)
	switch {
	case !on && !wakes && a.Class != ACCycle:
		return Result{Constraint: statekey.PowerOff}
	case m.noAC(tx, a.Target):
		return refuse(physical, "ac-off")
	case kept && !a.Skips:
		return refused(a.Target + "." + ev)
	case constraint != "":
		return refused(constraint)
	case !on && wakes:
		tx.forced = a.Forced
		if r := m.power(tx, now, Power{Computer: a.Target, Op: On}, false); !kept || r.Outcome != "" {
			return r
		}
	}
	if kept { // nothing else does: an answer with an outcome has the machine keep nothing of tx
		return Result{Outcome: Applied, Constraint: Skipped}
	}
	m.resetting(tx, a, on)
	switch d := m.delays[a.Target].Resets[a.Class]; {
	case !on:
		m.mains(tx, backend.Lit) // no other class goes on for a computer that is off
		m.realiseChoices(tx, m.pl.parts, ev)
		m.bringBack(tx, a.Target)
		m.follow(tx)
	case d > 0:
		// No BIOS waits through a reset that takes time: the POST after it waits anew.
		tx.cancel(a.Target, evAsk)
		tx.sched = append(tx.sched, pending{Due: now.Add(d), Target: a.Target, Event: ev})
	default:
		m.end(tx, now, a.Target, ev)
	}
	return Result{}
}

// resetting is what a reset does to a computer and its parts as it begins, whoever began it. The choices of the parts go through
// it as it ends. It is no reset of a computer that stays off, on being false: an AC cycle is one of its parts alone.
func (m *Core) resetting(tx *txn, a Reset, on bool) {
	ev := string(a.Class)
	if a.Class == ACCycle {
		m.undergo(tx, "", append(slices.Clone(lost), "ac-restore", string(ACCycle))...)
		m.supply(tx, m.pl.parts)
	}
	if a.Class != HostReset && tx.text(statekey.Region(a.Target, statekey.PowerRegion)) != statekey.PowerOff {
		m.effect(tx, a.Target, "power-off")
		m.fanOut(tx, a.Target, "power-off")
	}
	m.effect(tx, a.Target, ev)
	if on {
		m.countReset(tx, a.Target)
	}
	m.fanOut(tx, a.Target, ev)
	reached := m.reach(a.Target, ev)
	if a.Class == ACCycle {
		m.takeDown(tx, a.Target)
		m.mains(tx, backend.Dark)
		m.interrupt(tx, reached)
	}
	m.realiseImages(tx, reached, ev)
}

func (m *Core) allows(tx *txn, part, ev string) bool {
	g, ok := m.pl.guards[part][ev]
	if !ok {
		return true
	}
	return Met(tx.get, g)
}

// Met says whether g lets an event through, by what get reads: a key that cannot be read meets no guard.
func Met(get func(statekey.Key) (Value, bool), g platform.Guard) bool {
	v, ok := get(g.Key)
	return ok && v.Validity == Valid && (v.Text == g.Word) == g.Equal
}

// end ends, at at, the request or reset ev of a computer, which the computer and its children go through as a power
// change, and which starts its POST unless it leaves the computer off.
func (m *Core) end(tx *txn, at time.Time, computer, ev string) {
	key := statekey.Region(computer, statekey.PowerRegion)
	switch ev {
	case "power-off":
		tx.ending = computer
		m.effect(tx, computer, ev)
		tx.ending = ""
		m.fanOut(tx, computer, ev)
	case string(HostReset):
		m.realiseChoices(tx, m.reach(computer, ev), ev)
		if tx.waiting(computer) { // the BIOS has not let the host start, which a reset leaves so
			m.halts(tx, at, computer)
		} else {
			m.starts(tx, at, computer, backend.Reset)
		}
		return
	default:
		as := ev
		if ev == "power-on" { // off and on again is a DC cycle to the parts, one that a reset realises as it begins
			m.realiseImages(tx, m.reach(computer, ev), string(DCCycle))
			as = cmp.Or(tx.as, string(DCCycle))
		}
		if ev == string(ACCycle) {
			m.mains(tx, backend.Lit)
		}
		m.undergo(tx, computer, "power-on")
		tx.put(key, statekey.PowerOn)
		m.realiseChoices(tx, m.reach(computer, ev), as)
		m.fanOut(tx, computer, "power-on")
		m.starts(tx, at, computer, backend.Start)
		if ev == string(ACCycle) {
			m.bringBack(tx, computer)
		}
	}
	m.follow(tx)
}

// follow puts the node on main while any computer is not off or has a transition pending, and on standby
// otherwise.
func (m *Core) follow(tx *txn) {
	node := tx.text(statekey.UnitPower)
	if node == statekey.ACOff {
		return
	}
	next := statekey.Standby
	for id := range m.hw.Computers {
		if tx.text(statekey.Region(id, statekey.PowerRegion)) != statekey.PowerOff || tx.busy(id) {
			next = statekey.Main
		}
	}
	if next != node {
		tx.put(statekey.UnitPower, next)
	}
}

// constrained names the first power constraint, by id, that refuses the request ev; "" when none does. A part
// is healthy while it is present, a feed it has is there and its power region, if it has one, is on; it is asked only of a node
// with AC.
func (m *Core) constrained(tx *txn, ev string) string {
	absent := func(id string) bool { _, ok := tx.get(statekey.Faulted(id, statekey.FaultAbsent)); return ok }
	for _, r := range m.pl.rules {
		if r.ev != ev || r.When != "" && absent(r.When) {
			continue
		}
		n := 0
		for _, id := range m.pl.parts {
			v, charted := tx.get(statekey.Region(id, statekey.PowerRegion))
			if m.hw.Components[id].Kind == r.Kind && !absent(id) && !m.unfed(tx.lostFeeds, id) &&
				(!charted || v.Text == statekey.PowerOn) &&
				tx.text(statekey.Region(id, statekey.HealthRegion)) != statekey.HealthCritical {
				n++
			}
		}
		if n < r.Least {
			return r.id
		}
	}
	return ""
}

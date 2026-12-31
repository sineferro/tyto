// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
)

// Reseat pulls a component and puts it back, with every part it carries that did not go out on its own. Under a board
// that is out, they go back on it and stay out until it comes back.
type Reseat struct{ Component string }

func (a Reseat) form(m *Core, _ Source) (scope, bool) {
	return scope{}, m.isPart(a.Component)
}

func (a Reseat) do(m *Core, tx *txn, _ Source) Result {
	m.reseat(tx, a.Component)
	return Result{}
}

// Replace swaps a component for another of the same kind with a new serial, at Serial(Component), which the machine must hold.
// Identity is what else is stated of the new part's identity, at keys that the machine started with; what is left out is
// drawn, but for a part number, which stays, and all of it is written as it was at the start. The new part is reseated well,
// and no fault of the old one stands on it: no misseat, condition, kept health, set link width, or hold, freeze or offset of
// its signals.
//
// A part that is a controller needs no row for its serial number, which the machine then holds from then on. Places are the
// numbers that the new one has at the keys of places which show a number of the controller's and of no part.
type Replace struct {
	Component, Serial string
	Identity          map[statekey.Key]string
	Places            map[statekey.Key]string
	// First says that it is the one of the baseline, which the machine cannot tell of one whose serial number has no row.
	First bool
}

func (a Replace) form(m *Core, _ Source) (scope, bool) {
	// A new part is told by its serial number, from which its other numbers are drawn, so one that nothing binds makes none.
	_, bound := m.head.Value(statekey.Serial(a.Component))
	controls := len(m.bodied(a.Component)) > 0
	for k, text := range a.Places {
		if !controls || !m.placed(k, text) {
			return scope{}, false
		}
	}
	for k, text := range a.Identity {
		if m.mayState(m.head.Value, a.Component, k, text) != nil {
			return scope{}, false
		}
	}
	return scope{}, m.isPart(a.Component) && (bound || controls) && statekey.SerialKind.Fits("", a.Serial) == nil
}

// do puts a new part in place of one: reseated, with its identity, and with no fault the old one had standing, on
// its seating, its health or its signals. Nor has it the dirt of the old one.
func (a Replace) do(m *Core, tx *txn, _ Source) Result {
	m.discard(tx, a.Component)
	m.reseat(tx, a.Component)
	m.renew(tx, a)
	tx.renewed = append(tx.renewed, a.Component)
	if m.metal != nil {
		tx.clear(m.metal.fouls[a.Component])
	}
	if len(m.bodied(a.Component)) > 0 {
		m.swapped(tx, a)
	}
	tx.clear(statekey.Faulted(a.Component, statekey.FaultMisseat))
	for _, k := range []statekey.Key{tx.alarms.given(a.Component), statekey.Region(a.Component, statekey.KeptHealth)} {
		if _, ok := tx.get(k); ok {
			tx.put(k, statekey.HealthOK)
		}
	}
	if tx.alarms.isRated(a.Component) {
		tx.unkept = append(tx.unkept, a.Component)
	}
	for _, id := range m.sig.order {
		if strings.HasPrefix(id, a.Component+".") {
			for _, k := range []statekey.Key{statekey.Held(id), statekey.Biased(id)} {
				tx.clear(k)
			}
		}
	}
	if tx.crowded() {
		return refused(TooManyNumbers)
	}
	return Result{}
}

// Fault sets a named machine fault on a target, or clears it. Arg is the fault's parameter, such as the state
// a hung POST holds. A part taken out, absent, takes out every part it carries; one put back under a board that is out
// stays out until the board comes back.
type Fault struct {
	Target, Name, Arg string
	Clear             bool
}

func (a Fault) form(m *Core, _ Source) (scope, bool) {
	switch h, hosted := m.hosts[a.Target]; {
	case a.Name == statekey.FaultPostHang:
		return scope{}, hosted && len(h.Post) > 0 && (a.Clear || a.Arg != h.Complete &&
			slices.ContainsFunc(h.Post, func(s Step) bool { return s.State == a.Arg }))
	case a.Name == statekey.FaultApplyFails:
		return scope{}, hosted && len(h.Failures) > 0 && (a.Clear && a.Arg == "" ||
			!a.Clear && slices.Contains(h.Failures, a.Arg))
	case slices.Contains(HostFaults, a.Name):
		return scope{}, hosted && len(h.Post) > 0 && a.Arg == "" && (a.Name != statekey.FaultNoBoot || h.NoBoot != "")
	}
	return scope{}, a.Name == statekey.FaultAbsent && a.Arg == "" && m.isPart(a.Target)
}

func (a Fault) do(m *Core, tx *txn, _ Source) Result {
	switch a.Name {
	case statekey.FaultPostHang:
		m.hang(tx, tx.at, a)
	case statekey.FaultAbsent:
		m.pull(tx, a.Target, a.Clear)
	default:
		tx.set(statekey.Faulted(a.Target, a.Name), cell{v: Value{Text: a.Arg, Validity: Valid}, gone: a.Clear})
	}
	return Result{}
}

// HostFaults are the faults a host takes, a hung POST first.
var HostFaults = []string{statekey.FaultPostHang, statekey.FaultUnconsumed, statekey.FaultIgnoreOverride, statekey.FaultNoBoot}

// Link sets the width, in lanes, a component's link trains at, as a layer driving its bus would; 0 is a link down. It
// holds until a reseat trains the link at its width again. What the link shows is the width set, capped by the faults
// standing on the part: none while it is out, its width seated badly while it sits badly.
type Link struct {
	Component string
	Width     int
}

func (a Link) form(m *Core, _ Source) (scope, bool) {
	l, ok := m.pl.links[a.Component]
	return scope{seats: []string{a.Component}}, ok && a.Width >= 0 && a.Width <= l.width
}

func (a Link) do(m *Core, tx *txn, _ Source) Result {
	tx.put(statekey.Region(a.Component, statekey.LinkSet), strconv.Itoa(a.Width))
	return Result{}
}

// Links sets many links, of parts and of network ports, at one instant: all of them, or none where one would be refused. No part
// and no port is named twice.
type Links struct {
	Links []Link
	Ports []PortLink
}

func (a Links) form(m *Core, from Source) (scope, bool) {
	var all scope
	sets := map[statekey.Key]bool{}
	for _, l := range a.Links {
		s, ok := l.form(m, from)
		if !ok {
			return scope{}, false
		}
		sets[statekey.Region(l.Component, statekey.LinkSet)] = true
		all.seats = append(all.seats, s.seats...)
	}
	for _, p := range a.Ports {
		if _, ok := p.form(m, from); !ok {
			return scope{}, false
		}
		sets[statekey.LinkDown(p.Computer, p.Port)] = true
	}
	n := len(a.Links) + len(a.Ports)
	return all, n > 0 && len(sets) == n
}

func (a Links) do(m *Core, tx *txn, from Source) Result {
	for _, l := range a.Links {
		if r := l.do(m, tx, from); r.Outcome != "" {
			return r
		}
	}
	// The ports that come up make room for those that go down, as it is one instant, whatever the order they are named in.
	for _, down := range []bool{false, true} {
		for _, p := range a.Ports {
			if p.Down != down {
				continue
			}
			if r := p.do(m, tx, from); r.Outcome != "" {
				return r
			}
		}
	}
	return Result{}
}

// Misseat leaves a component badly seated: its link and that of every part it carries train at most at their width
// seated badly, as the platform states it, half their width where it does not, until a reseat seats it.
type Misseat struct{ Component string }

func (a Misseat) form(m *Core, _ Source) (scope, bool) {
	return scope{seats: []string{a.Component}}, m.misseats(a.Component)
}

func (a Misseat) do(m *Core, tx *txn, _ Source) Result {
	tx.put(statekey.Faulted(a.Component, statekey.FaultMisseat), "")
	return Result{}
}

// Condition sets a condition on a component, with the health it gives the part, HealthWarning or HealthCritical, or ends the
// part's condition with HealthOK. A part whose health is critical is not healthy to a power constraint. A part whose
// health alarms may worsen shows the worst of its condition and of what they give; a computer takes a condition only so.
type Condition struct{ Component, Health string }

func (a Condition) form(m *Core, _ Source) (scope, bool) {
	return scope{}, (m.isPart(a.Component) || m.head.alarms.isRated(a.Component)) && slices.Contains(statekey.Healths, a.Health)
}

// do gives a part the health a condition gives it, which the health kept takes where it is worse; one ended
// leaves the health kept as it was.
func (a Condition) do(m *Core, tx *txn, _ Source) Result {
	if tx.alarms.isRated(a.Component) {
		tx.put(tx.alarms.given(a.Component), a.Health)
		return Result{}
	}
	tx.put(statekey.Region(a.Component, statekey.HealthRegion), a.Health)
	kept := statekey.Region(a.Component, statekey.KeptHealth)
	was := statekey.HealthOK
	if v, ok := tx.get(kept); ok {
		was = v.Text
	}
	if slices.Index(statekey.Healths, a.Health) > slices.Index(statekey.Healths, was) {
		tx.put(kept, a.Health)
	}
	return Result{}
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
			tx.put(statekey.Region(p, statekey.LinkSet), strconv.Itoa(l.width))
		}
	}
	m.interrupt(tx, seated)
	m.unplug(tx, seated)
	tx.lost = append(tx.lost, seated...)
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
		tx.clear(statekey.Faulted(p, statekey.FaultMisseat))
	}
	if outcome == platform.ReseatMisseats && m.misseats(part) {
		tx.put(statekey.Faulted(part, statekey.FaultMisseat), "")
	}
}

// pull takes a part out, and with it every part it carries that is not out already, marked out by it, which cuts the apply
// of each; or puts it back.
func (m *Core) pull(tx *txn, part string, back bool) {
	if back {
		_, out := tx.get(statekey.Faulted(part, statekey.FaultAbsent))
		if seated, in := m.putBack(tx, part); out && in {
			// They were without power while they were out, as they are through a reseat.
			m.realise(tx, seated, string(ACCycle))
			m.supply(tx, seated)
			m.serve(tx, seated)
		}
		return
	}
	for _, p := range m.seated(nil, part) {
		if _, out := tx.get(statekey.Faulted(p, statekey.FaultAbsent)); !out || p == part {
			by := part
			if p == part {
				by = ""
			}
			tx.put(statekey.Faulted(p, statekey.FaultAbsent), by)
			m.interrupt(tx, []string{p})
			m.unplug(tx, []string{p})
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
			if _, out := tx.get(statekey.Faulted(p, statekey.FaultAbsent)); out {
				tx.renewed = append(tx.renewed, p)
			}
			tx.clear(statekey.Faulted(p, statekey.FaultAbsent))
		} else {
			tx.put(statekey.Faulted(p, statekey.FaultAbsent), by)
		}
	}
	mark(part)
	back := []string{part}
	for _, p := range m.seated(nil, part)[1:] {
		if !slices.Contains(back, m.hw.Components[p].Board) {
			continue
		}
		if v, out := tx.get(statekey.Faulted(p, statekey.FaultAbsent)); out && v.Text == "" {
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
		if _, out := tx.get(statekey.Faulted(b, statekey.FaultAbsent)); out {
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
		if v, ok := tx.get(statekey.Region(p, statekey.PowerRegion)); ok {
			return v.Text == statekey.PowerOn
		}
	}
	for c := range m.hw.Computers {
		if tx.text(statekey.Region(c, statekey.PowerRegion)) == statekey.PowerOn {
			return true
		}
	}
	return false
}

// seated is part and every part it carries, at any depth.
func (m *Core) seated(out []string, part string) []string {
	out = append(out, part)
	for _, p := range m.pl.carries[part] {
		out = m.seated(out, p)
	}
	return out
}

// shown is the width a part's link shows, as get reads the state: the one it trains at, as far as the bridges that it is
// behind leave it that.
func (m *Core) shown(get func(statekey.Key) (Value, bool), part string) string {
	lanes, _ := m.reached(get, "", part, nil)
	return strconv.Itoa(min(m.trained(get, part), lanes))
}

// trained is the width that a part's link is set to train at, capped by the faults standing on it: none while it or a part
// carrying it is out, and its width seated badly while it or a part carrying it sits badly.
func (m *Core) trained(get func(statekey.Key) (Value, bool), part string) int {
	l := m.pl.links[part]
	v, _ := get(statekey.Region(part, statekey.LinkSet))
	w, _ := strconv.Atoi(v.Text)
	for p := part; p != ""; p = m.hw.Components[p].Board {
		if _, out := get(statekey.Faulted(p, statekey.FaultAbsent)); out {
			return 0
		}
		if _, bad := get(statekey.Faulted(p, statekey.FaultMisseat)); bad {
			w = min(w, l.misseated)
		}
	}
	return w
}

// startLinks gives a start the widths of the links that it leaves out. One that gives a link no set width takes the width it
// shows as set, as a capture shows it, or else the link's own, which it is also where the bridges above the link are why it
// shows what it does.
func (m *Core) startLinks(vals map[statekey.Key]Value) {
	get := func(k statekey.Key) (Value, bool) { v, ok := vals[k]; return v, ok }
	var seen []string
	for id, l := range m.pl.links {
		set := statekey.Region(id, statekey.LinkSet)
		if _, ok := vals[set]; ok {
			continue
		}
		if v, ok := vals[statekey.Region(id, statekey.LinkWidth)]; ok {
			vals[set] = v
			seen = append(seen, id)
		} else {
			vals[set] = Value{Text: strconv.Itoa(l.width), Validity: Valid}
		}
	}
	for _, id := range seen {
		set := statekey.Region(id, statekey.LinkSet)
		was := vals[set]
		vals[set] = Value{Text: strconv.Itoa(m.pl.links[id].width), Validity: Valid}
		if w := m.shown(get, id); w != was.Text || w == strconv.Itoa(m.trained(get, id)) {
			vals[set] = was
		}
	}
	for id := range m.pl.links {
		shown := statekey.Region(id, statekey.LinkWidth)
		w := m.shown(get, id)
		if _, ok := vals[shown]; !ok || w != strconv.Itoa(m.trained(get, id)) {
			vals[shown] = Value{Text: w, Validity: Valid}
		}
	}
}

// retakeLinks takes the widths shown in vals, a snapshot's, anew. One of another level may have been behind bridges that this
// machine's layout does not have it behind, so a narrower width than the link has by itself is no fault of the snapshot, as a
// wider one is.
func (m *Core) retakeLinks(vals map[statekey.Key]Value) {
	get := func(k statekey.Key) (Value, bool) { v, ok := vals[k]; return v, ok }
	for id := range m.pl.links {
		k := statekey.Region(id, statekey.LinkWidth)
		if v, ok := vals[k]; ok && widthText(v.Text, m.trained(get, id)) {
			v.Text = m.shown(get, id)
			vals[k] = v
		}
	}
}

// relink shows each link at the width its set width, its faults and the bridges above it give it.
func (m *Core) relink(tx *txn) {
	for _, id := range m.pl.parts {
		if _, ok := m.pl.links[id]; !ok {
			continue
		}
		k := statekey.Region(id, statekey.LinkWidth)
		if w := m.shown(tx.get, id); tx.text(k) != w {
			tx.put(k, w)
		}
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
	rated := false
	for _, p := range parts {
		if part == "" && m.unfed(tx.lostFeeds, p) {
			continue
		}
		h, k := tx.alarms.given(p), statekey.Region(p, statekey.KeptHealth)
		if v, ok := tx.get(h); ok && ends && v.Text != statekey.HealthOK {
			tx.put(h, statekey.HealthOK)
		}
		if tx.alarms.isRated(p) {
			if rated = true; keeps {
				tx.unkept = append(tx.unkept, p)
			}
			continue
		}
		now := tx.text(h)
		if now == "" {
			now = statekey.HealthOK
		}
		if v, ok := tx.get(k); ok && keeps && v.Text != now {
			tx.put(k, now)
		}
	}
	if rated { // for a guard of the same act, before the readings are judged
		m.judgeAlarms(tx, false)
		m.updateHealth(tx)
	}
}

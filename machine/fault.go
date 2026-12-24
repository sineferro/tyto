// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/roost/platform"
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

// Replace swaps a component for another of the same kind with a new serial, at Serial(Component), which the
// machine must hold. The new part is reseated well, and no fault of the old one stands on it: no misseat, condition,
// kept health, set link width, or hold, freeze or offset of its signals.
type Replace struct{ Component, Serial string }

func (a Replace) form(m *Core, _ Source) (scope, bool) {
	// A part whose serial nothing binds would be replaced to no effect anyone could see.
	_, bound := m.head.Value(Serial(a.Component))
	return scope{}, m.isPart(a.Component) && bound && a.Serial != "" && savable(a.Serial)
}

// do puts a new part in place of one: reseated, with its serial, and with no fault the old one had standing, on
// its seating, its health or its signals.
func (a Replace) do(m *Core, tx *txn, _ Source) Result {
	m.discard(tx, a.Component)
	m.reseat(tx, a.Component)
	tx.put(Serial(a.Component), a.Serial)
	tx.clear(Faulted(a.Component, FaultMisseat))
	for _, k := range []Key{Region(a.Component, HealthRegion), Region(a.Component, KeptHealth)} {
		if _, ok := tx.get(k); ok {
			tx.put(k, HealthOK)
		}
	}
	for _, id := range m.sig.order {
		if strings.HasPrefix(id, a.Component+".") {
			for _, k := range []Key{Held(id), Biased(id)} {
				tx.clear(k)
			}
		}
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
	case a.Name == FaultPostHang:
		return scope{}, hosted && len(h.Post) > 0 && (a.Clear || a.Arg != h.Complete &&
			slices.ContainsFunc(h.Post, func(s Step) bool { return s.State == a.Arg }))
	case a.Name == FaultApplyFails:
		return scope{}, hosted && len(h.Failures) > 0 && (a.Clear && a.Arg == "" ||
			!a.Clear && slices.Contains(h.Failures, a.Arg))
	case slices.Contains(HostFaults, a.Name):
		return scope{}, hosted && len(h.Post) > 0 && a.Arg == "" && (a.Name != FaultNoBoot || h.NoBoot != "")
	}
	return scope{}, a.Name == FaultAbsent && a.Arg == "" && m.isPart(a.Target)
}

func (a Fault) do(m *Core, tx *txn, _ Source) Result {
	switch a.Name {
	case FaultPostHang:
		m.hang(tx, tx.at, a)
	case FaultAbsent:
		m.pull(tx, a.Target, a.Clear)
	default:
		tx.set(Faulted(a.Target, a.Name), cell{v: Value{Text: a.Arg, Validity: Valid}, gone: a.Clear})
	}
	return Result{}
}

const (
	FaultAbsent   = "absent"
	FaultPostHang = "post-hang"
	FaultMisseat  = "misseat"
	faultHold     = "hold"
	faultOffset   = "offset"
	// FaultDark is a part a flash left dead until it is replaced, and FaultFallback a part whose last flash was
	// interrupted and left it on its other image until a flash completes or it is replaced. Neither is set by a Fault.
	FaultDark     = "dark"
	FaultFallback = "fallback"
)

// The faults a host takes besides a hung POST, each until it is cleared: its POST leaves the settings staged for it
// unapplied, the next boot that consumes a boot request boots the default device instead (a fault spent by that boot),
// or its POST finds nothing to boot and ends at the host's no-boot state.
const (
	FaultUnconsumed     = "settings-unconsumed"
	FaultIgnoreOverride = "override-ignored-once"
	FaultNoBoot         = "no-bootable-device"
)

// FaultApplyFails is a host's next POST that has settings staged failing to apply them, a fault spent by that POST. Its
// Arg is the id of the message the failure shows, one of those its host states; a clear names none.
const FaultApplyFails = "settings-apply-fails"

// HostFaults are the faults a host takes, a hung POST first.
var HostFaults = []string{FaultPostHang, FaultUnconsumed, FaultIgnoreOverride, FaultNoBoot}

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
	tx.put(Region(a.Component, LinkSet), strconv.Itoa(a.Width))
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
	sets := map[Key]bool{}
	for _, l := range a.Links {
		s, ok := l.form(m, from)
		if !ok {
			return scope{}, false
		}
		sets[Region(l.Component, LinkSet)] = true
		all.seats = append(all.seats, s.seats...)
	}
	for _, p := range a.Ports {
		if _, ok := p.form(m, from); !ok {
			return scope{}, false
		}
		sets[LinkDown(p.Computer, p.Port)] = true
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
	tx.put(Faulted(a.Component, FaultMisseat), "")
	return Result{}
}

// Condition sets a condition on a component, with the health it gives the part, HealthWarning or HealthCritical, or
// ends the part's condition with HealthOK. A part whose condition is critical is not healthy to a power constraint.
type Condition struct{ Component, Health string }

func (a Condition) form(m *Core, _ Source) (scope, bool) {
	return scope{}, m.isPart(a.Component) && slices.Contains(Healths, a.Health)
}

// do gives a part the health a condition gives it, which the health kept takes where it is worse; one ended
// leaves the health kept as it was.
func (a Condition) do(m *Core, tx *txn, _ Source) Result {
	tx.put(Region(a.Component, HealthRegion), a.Health)
	kept := Region(a.Component, KeptHealth)
	was := HealthOK
	if v, ok := tx.get(kept); ok {
		was = v.Text
	}
	if slices.Index(Healths, a.Health) > slices.Index(Healths, was) {
		tx.put(kept, a.Health)
	}
	return Result{}
}

// The health words of a part.
const (
	HealthOK       = "ok"
	HealthWarning  = "warning"
	HealthCritical = "critical"
)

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
		tx.clear(Faulted(p, FaultMisseat))
	}
	if outcome == platform.ReseatMisseats && m.misseats(part) {
		tx.put(Faulted(part, FaultMisseat), "")
	}
}

// pull takes a part out, and with it every part it carries that is not out already, marked out by it, which cuts the apply
// of each; or puts it back.
func (m *Core) pull(tx *txn, part string, back bool) {
	if back {
		_, out := tx.get(Faulted(part, FaultAbsent))
		if seated, in := m.putBack(tx, part); out && in {
			// They were without power while they were out, as they are through a reseat.
			m.realise(tx, seated, string(ACCycle))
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
			tx.put(Faulted(p, FaultAbsent), by)
			m.interrupt(tx, []string{p})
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
			tx.clear(Faulted(p, FaultAbsent))
		} else {
			tx.put(Faulted(p, FaultAbsent), by)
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

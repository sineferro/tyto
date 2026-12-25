// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"maps"
	"slices"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine/backend"
)

// Install is an image that has arrived for a computer, whoever sent it and by whatever way: it sets the versions of Images,
// all at once, one at least of the part that the computer's hardware installs. The computer resets, or starts where it is off,
// through the guards of any reset or start, and then runs the install in place of what it holds, for the time that its hardware
// says. The versions wait in the applying slots from the arrival on. At the end each lands as a flashed one does, and the
// computer resets itself. A cut of its power or a reset, from the arrival on, leaves what each firmware's rule says; its
// controller's reset leaves the install be. The machine refuses one of a computer that is in a transition, that another is being
// installed on, and one for a part that is out, dark or applying an image. What its hardware has a computer run only while is not
// asked of an install, but of the start that ends it, or that a cut makes. What waited in the slots that the image sets is gone:
// an image that arrives takes its place, as a flash's does.
type Install struct {
	Computer string
	Images   []InstallImage
}

// InstallImage is the version that an Install writes into one firmware of a component.
type InstallImage struct{ Component, Firmware, Version string }

func (a Install) form(m *Core, _ Source) (scope, bool) {
	in := m.hw.Hosts[a.Computer].Install
	if in == nil {
		return scope{}, false
	}
	written, installs := m.writtenFor(a.Computer), false
	for i, im := range a.Images {
		if !m.holds(im.Component, im.Firmware) || !slices.Contains(written, im.Component) || im.Version == "" ||
			!savable(im.Version) || slices.ContainsFunc(a.Images[:i], func(o InstallImage) bool {
			return o.Component == im.Component && o.Firmware == im.Firmware
		}) {
			return scope{}, false
		}
		installs = installs || im.Component == in.Part
	}
	return scope{computer: a.Computer}, installs
}

func (a Install) do(m *Core, tx *txn, _ Source) Result {
	c := a.Computer
	switch {
	case tx.text(statekey.UnitPower) == statekey.ACOff:
		return refused(statekey.ACOff)
	case tx.busy(c):
		return refused(InTransition)
	case tx.text(statekey.Region(c, statekey.Halted)) == statekey.Installing:
		return refused(statekey.Installing)
	}
	for _, im := range a.Images {
		if r := reachable(tx, im.Component); r.Outcome != "" {
			return r
		}
		if tx.scheduled(im.Component, evApplyDone) >= 0 {
			return refused(statekey.Applying)
		}
		tx.clear(statekey.Slot(im.Component, im.Firmware, statekey.Pending))
	}
	tx.cancel(c, evAsk) // no BIOS is to be waited for: the POST that it holds is not to come
	tx.arrived = &a
	var r Result
	if tx.text(statekey.Region(c, statekey.PowerRegion)) == statekey.PowerOn {
		r = m.reset(tx, tx.at, Reset{Target: c, Class: HostReset}, false)
	} else {
		r = m.power(tx, tx.at, Power{Computer: c, Op: On}, false)
	}
	tx.receive()
	return r
}

// receive puts the versions of the image that arrived in tx, if any, in their applying slots. They come there only once the
// reset that begins the install has taken what was under way, which it would take them for.
func (tx *txn) receive() {
	if tx.arrived == nil {
		return
	}
	for _, im := range tx.arrived.Images {
		tx.put(statekey.Slot(im.Component, im.Firmware, statekey.Applying), im.Version)
	}
	tx.arrived = nil
}

// evInstall is the transition that ends an install, of the computer.
const evInstall = "install"

// writtenFor is the parts whose firmware the controllers that power a computer write, sorted.
func (m *Core) writtenFor(computer string) []string {
	var out []string
	for _, id := range slices.Sorted(maps.Keys(m.hw.Wiring)) {
		if m.hw.Wiring[id].Power == computer {
			out = append(out, m.pl.flashes[id]...)
		}
	}
	return out
}

// awaits says whether part holds versions of an install: an apply of its own has an end, and those have the computer's.
func (m *Core) awaits(tx *txn, part string) bool {
	return tx.scheduled(part, evApplyDone) < 0 && slices.ContainsFunc(m.hw.Components[part].Firmware, func(f string) bool {
		_, held := tx.get(statekey.Slot(part, f, statekey.Applying))
		return held
	})
}

// installing is the parts that hold versions of an install of the computer.
func (m *Core) installing(tx *txn, computer string) []string {
	return slices.DeleteFunc(m.writtenFor(computer), func(p string) bool { return !m.awaits(tx, p) })
}

// installs has a computer that starts at at run the install that waits for it, if any, and says whether one did.
func (m *Core) installs(tx *txn, at time.Time, computer string) bool {
	if len(m.installing(tx, computer)) == 0 {
		return false
	}
	in := m.hw.Hosts[computer].Install
	tx.put(statekey.Region(computer, statekey.Halted), statekey.Installing)
	m.progress(tx, computer, in.State, at)
	m.told(tx, computer, backend.Kill)
	tx.sched = append(tx.sched, pending{Due: at.Add(in.For), Target: computer, Event: evInstall})
	return true
}

// installed ends the install of a computer at at: what it wrote lands, and the computer resets. The reset is the install's own
// act, as a guest's is, so that no guard keeps it.
func (m *Core) installed(tx *txn, at time.Time, computer string) {
	for _, part := range m.installing(tx, computer) {
		m.flashed(tx, part)
	}
	m.reset(tx, at, Reset{Target: computer, Class: HostReset}, true)
}

// bootless says whether a POST of computer finds nothing to boot, by what get reads: a fault has it so, or an install that was
// cut left the part that it is for dark or in recovery.
func (m *Core) bootless(get func(statekey.Key) (Value, bool), computer string) bool {
	if _, armed := get(statekey.Faulted(computer, statekey.FaultNoBoot)); armed {
		return true
	}
	in := m.hw.Hosts[computer].Install
	if in == nil {
		return false
	}
	_, dark := get(statekey.Faulted(in.Part, statekey.FaultDark))
	return dark || slices.ContainsFunc(m.hw.Components[in.Part].Firmware, func(f string) bool {
		r, _ := m.hw.FirmwareRule(in.Part, f)
		v, _ := get(statekey.Slot(in.Part, f, statekey.Active))
		return r.Interrupted == platform.Recovery && v.Text == r.Recovery
	})
}

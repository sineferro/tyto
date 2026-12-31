// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"maps"
	"slices"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine/fw"
)

// WriteSlot puts an image of one firmware kind of a component into one of its slots. A controller writes only
// the pending slot; the operator writes any, as a fixture several releases behind needs. An image of a kind no
// reset need realise lands in the active slot whichever is named. A controller writes no part
// that is out, dark or applying an image of the firmware. The operator, who has the part at hand, writes any, and a pending
// image takes the place of the one being applied.
type WriteSlot struct{ Component, Firmware, Slot, Version string }

func (a WriteSlot) form(m *Core, _ Source) (scope, bool) {
	return scope{flash: []string{a.Component}, active: a.Slot == statekey.Active}, m.holds(a.Component, a.Firmware) &&
		a.Version != "" && savable(a.Version) && (a.Slot == statekey.Active || a.Slot == statekey.Pending)
}

func (a WriteSlot) do(m *Core, tx *txn, from Source) Result {
	if from.Kind != Operator {
		if r := m.writable(tx, a.Component, a.Firmware); r.Outcome != "" {
			return r
		}
	} else if a.Slot == statekey.Pending {
		m.drop(tx, a.Component, a.Firmware)
	}
	if a.Slot == statekey.Active || m.pl.slots[statekey.Slot(a.Component, a.Firmware, a.Slot)] == fw.None {
		m.activate(tx, a.Component, a.Firmware, a.Version)
	} else {
		tx.put(statekey.Slot(a.Component, a.Firmware, a.Slot), a.Version)
	}
	return Result{}
}

// Flash is a controller writing images into the firmware of components, all of them or, refused, none. Each image is
// held in its part's applying slot for its For, and then lands in its pending slot, or in its active one where no
// reset need realise it. A part's apply is one transition, however many of its firmwares it writes: an image for a
// part already applying joins it, and the apply ends at the later of the two ends. A cut, or a reset that reaches the
// part, while it applies leaves what the firmware's rule says. An image of no time lands at once.
type Flash struct{ Images []FlashImage }

func (a Flash) form(m *Core, from Source) (scope, bool) {
	var s scope
	for i, im := range a.Images {
		if !m.holds(im.Component, im.Firmware) || im.Version == "" || !savable(im.Version) || im.For < 0 ||
			im.For > platform.MaxApply || slices.ContainsFunc(a.Images[:i], func(o FlashImage) bool {
			return o.Component == im.Component && o.Firmware == im.Firmware
		}) {
			return scope{}, false
		}
		s.flash = append(s.flash, im.Component)
	}
	return s, len(a.Images) > 0 && from.Kind != Operator
}

// do starts writing the images of a, all of them or none: it refuses them where a part is not writable. An image drops
// the pending one of its slot, which it overwrites.
func (a Flash) do(m *Core, tx *txn, _ Source) Result {
	for _, im := range a.Images {
		k := statekey.Slot(im.Component, im.Firmware, statekey.Applying)
		if r := m.writable(tx, im.Component, im.Firmware); r.Outcome != "" {
			return r
		}
		tx.clear(statekey.Slot(im.Component, im.Firmware, statekey.Pending))
		if im.For <= 0 {
			m.land(tx, im.Component, im.Firmware, im.Version)
			continue
		}
		tx.put(k, im.Version)
		due := tx.at.Add(im.For)
		if i := tx.scheduled(im.Component, evApplyDone); i >= 0 {
			if due.After(tx.sched[i].Due) {
				tx.sched[i].Due = due
			}
		} else {
			tx.sched = append(tx.sched, pending{Due: due, Target: im.Component, Event: evApplyDone})
		}
	}
	return Result{}
}

// writable refuses a write of a part's firmware where the part is out or dark, or is applying an image of that firmware, or is
// written by an install.
func (m *Core) writable(tx *txn, part, firmware string) Result {
	if r := reachable(tx, part); r.Outcome != "" {
		return r
	}
	if _, held := tx.get(statekey.Slot(part, firmware, statekey.Applying)); held || m.awaits(tx, part) {
		return refused(statekey.Applying)
	}
	return Result{}
}

// reachable refuses a write to a part that is out or dark.
func reachable(tx *txn, part string) Result {
	for _, fault := range []string{statekey.FaultAbsent, statekey.FaultDark} {
		if _, stands := tx.get(statekey.Faulted(part, fault)); stands {
			return refused(fault)
		}
	}
	return Result{}
}

// FlashImage is the version a Flash writes into one firmware of a component, and how long the write takes.
type FlashImage struct {
	Component, Firmware, Version string
	For                          time.Duration
}

// realiseOwn is a controller's own reset, which realises the images and choices of its class in what it flashes. An install is
// the computer's, which goes on. Whatever else a controller's restart does is the controller's.
func (m *Core) realiseOwn(tx *txn, a Reset) Result {
	controller := a.Target
	if tx.text(statekey.UnitPower) == statekey.ACOff {
		return refused("ac-off")
	}
	m.booted(tx, controller)
	if controller == m.keeper {
		m.forgetVolatile(tx)
	}
	for _, part := range m.pl.flashes[controller] {
		m.undergo(tx, part, string(ControllerReset))
	}
	if !a.Spares {
		m.interrupt(tx, slices.DeleteFunc(slices.Clone(m.pl.flashes[controller]), func(p string) bool { return m.awaits(tx, p) }))
	}
	m.realise(tx, m.pl.flashes[controller], string(ControllerReset))
	return Result{}
}

// realise has the choices and the pending images of those of parts that are there and fed go through ev.
func (m *Core) realise(tx *txn, parts []string, ev string) {
	m.realiseChoices(tx, parts, ev)
	m.realiseImages(tx, parts, ev)
}

// realiseImages makes active the pending images that ev realises in those of parts that are there and fed.
func (m *Core) realiseImages(tx *txn, parts []string, ev string) {
	for _, part := range parts {
		if _, out := tx.get(statekey.Faulted(part, statekey.FaultAbsent)); out || m.unfed(tx.lostFeeds, part) {
			continue
		}
		for _, f := range m.hw.Components[part].Firmware {
			k := statekey.Slot(part, f, statekey.Pending)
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
	k := statekey.Slot(part, firmware, statekey.Active)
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
		staged := tx.keys(statekey.StagedKey, c)
		if h.SettingsPart != part || h.SettingsFirmware != firmware || h.KeepSettings || len(staged) == 0 {
			continue
		}
		for _, s := range staged {
			tx.drop(s)
		}
		tx.put(statekey.Region(c, statekey.SettingsEmptied), part)
	}
}

// land puts a written image where it waits for its reset, or where it is active when no reset need realise it, and
// a completed write ends the mark an interrupted one left.
func (m *Core) land(tx *txn, part, firmware, version string) {
	if m.pl.slots[statekey.Slot(part, firmware, statekey.Pending)] == fw.None {
		m.activate(tx, part, firmware, version)
	} else {
		tx.put(statekey.Slot(part, firmware, statekey.Pending), version)
	}
	tx.clear(statekey.Faulted(part, statekey.FaultFallback))
}

// flashed ends the apply of a part: each image it holds in an applying slot lands.
func (m *Core) flashed(tx *txn, part string) {
	for _, f := range m.hw.Components[part].Firmware {
		k := statekey.Slot(part, f, statekey.Applying)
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
			k := statekey.Slot(part, f, statekey.Applying)
			if _, ok := tx.get(k); !ok {
				continue
			}
			ended = true
			tx.drop(k)
			switch r, _ := m.hw.FirmwareRule(part, f); r.Interrupted {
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
			tx.set(statekey.Faulted(part, statekey.FaultDark), cell{v: Value{Validity: Valid}})
			tx.clear(statekey.Faulted(part, statekey.FaultFallback))
		case fellBack:
			tx.put(statekey.Faulted(part, statekey.FaultFallback), statekey.FaultFallback)
		default:
			tx.clear(statekey.Faulted(part, statekey.FaultFallback))
		}
		tx.cancel(part, evApplyDone)
	}
}

// drop ends the apply of one firmware of a part with no outcome, and with it the part's where it applies no other.
func (m *Core) drop(tx *txn, part, firmware string) {
	tx.clear(statekey.Slot(part, firmware, statekey.Applying))
	if !slices.ContainsFunc(m.hw.Components[part].Firmware, func(f string) bool {
		_, held := tx.get(statekey.Slot(part, f, statekey.Applying))
		return held
	}) {
		tx.cancel(part, evApplyDone)
	}
}

// discard drops the images a part had pending or was applying, what was chosen of it, and what an outcome left: it is a new
// part.
func (m *Core) discard(tx *txn, part string) {
	for _, f := range m.hw.Components[part].Firmware {
		tx.clear(statekey.Slot(part, f, statekey.Pending))
		m.drop(tx, part, f)
	}
	m.unchoose(tx, part)
	tx.clear(statekey.Faulted(part, statekey.FaultDark))
	tx.clear(statekey.Faulted(part, statekey.FaultFallback))
}

// evApplyDone is the transition that ends a part's firmware apply.
const evApplyDone = "apply-done"

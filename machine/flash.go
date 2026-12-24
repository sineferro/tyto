// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"maps"
	"slices"
	"time"

	"github.com/sineferro/tyto/machine/fw"
	"github.com/sineferro/tyto/platform"
)

// WriteSlot puts an image of one firmware kind of a component into one of its slots. A controller writes only
// the pending slot; the operator writes any, as a fixture several releases behind needs. An image of a kind no
// reset need realise lands in the active slot whichever is named.
type WriteSlot struct{ Component, Firmware, Slot, Version string }

func (a WriteSlot) form(m *Core, _ Source) (scope, bool) {
	return scope{flash: []string{a.Component}, active: a.Slot == Active}, m.holds(a.Component, a.Firmware) &&
		a.Version != "" && savable(a.Version) && (a.Slot == Active || a.Slot == Pending)
}

func (a WriteSlot) do(m *Core, tx *txn, _ Source) Result {
	if a.Slot == Active || m.pl.slots[Slot(a.Component, a.Firmware, a.Slot)] == fw.None {
		m.activate(tx, a.Component, a.Firmware, a.Version)
	} else {
		tx.put(Slot(a.Component, a.Firmware, a.Slot), a.Version)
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

// do starts writing the images of a, all of them or none: it refuses them where a part is dark or already applying
// the firmware. An image drops the pending one of its slot, which it overwrites.
func (a Flash) do(m *Core, tx *txn, _ Source) Result {
	for _, im := range a.Images {
		k := Slot(im.Component, im.Firmware, Applying)
		if _, dark := tx.get(Faulted(im.Component, FaultDark)); dark {
			return refused(FaultDark)
		}
		if _, held := tx.get(k); held {
			return refused(Applying)
		}
		tx.clear(Slot(im.Component, im.Firmware, Pending))
		if im.For <= 0 {
			m.land(tx, im.Component, im.Firmware, im.Version)
			continue
		}
		tx.put(k, im.Version)
		due := tx.at.Add(im.For)
		if i := tx.scheduled(im.Component, evApplyDone); i >= 0 {
			tx.sched[i].Due = later(tx.sched[i].Due, due)
		} else {
			tx.sched = append(tx.sched, pending{Due: due, Target: im.Component, Event: evApplyDone})
		}
	}
	return Result{}
}

// FlashImage is the version a Flash writes into one firmware of a component, and how long the write takes.
type FlashImage struct {
	Component, Firmware, Version string
	For                          time.Duration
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
	tx.clear(Faulted(part, FaultFallback))
}

// flashed ends the apply of a part: each image it holds in an applying slot lands.
func (m *Core) flashed(tx *txn, part string) {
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
			tx.clear(Faulted(part, FaultFallback))
		case fellBack:
			tx.put(Faulted(part, FaultFallback), FaultFallback)
		default:
			tx.clear(Faulted(part, FaultFallback))
		}
		tx.cancel(part, evApplyDone)
	}
}

// discard drops the apply of a part with no outcome, and what an outcome left: it is a new part.
func (m *Core) discard(tx *txn, part string) {
	for _, f := range m.hw.Components[part].Firmware {
		tx.clear(Slot(part, f, Applying))
	}
	tx.cancel(part, evApplyDone)
	tx.clear(Faulted(part, FaultDark))
	tx.clear(Faulted(part, FaultFallback))
}

// evApplyDone is the transition that ends a part's firmware apply.
const evApplyDone = "apply-done"

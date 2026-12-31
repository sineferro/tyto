// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"slices"
	"strconv"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine/backend"
)

// PartOf says whether part is one of the computer's: seated below it, or flashed for it alone.
func (m *Core) PartOf(computer, part string) bool {
	return slices.Contains(m.reach(computer, ""), part)
}

func (m *Core) fanOut(tx *txn, part, ev string) {
	for _, k := range m.pl.kids[part] {
		m.deliver(tx, k, ev)
	}
}

// deliver gives a part the event its parent sends: the part ignores it, or takes it as it is or as another event,
// unless its guard on that event fails, and then passes it on to its children. An ignoring or guarded part
// stops the event below it, and so does one that no feed gives power.
func (m *Core) deliver(tx *txn, part, ev string) {
	act, ok := m.hw.Statechart[part].ParentEvents[ev]
	if !ok || m.unfed(tx.lostFeeds, part) {
		return
	}
	if act != platform.Propagate {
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
	pk, bk := statekey.Region(part, statekey.PowerRegion), statekey.Region(part, statekey.BootProgress)
	was, hasPower := tx.get(pk)
	_, hasBoot := tx.get(bk)
	switch ev {
	case "ac-loss", "power-off", "standby", "dc-cycle", "ac-cycle":
		// A part that loses its power ends its apply. No chart takes a controller's this way: it is on standby power.
		m.interrupt(tx, []string{part})
		tx.lost = m.riders(append(tx.lost, part), part)
		if _, computer := m.hw.Computers[part]; computer {
			m.cut(tx, part)
			m.told(tx, part, backend.Kill)
		}
	}
	switch ev {
	case "ac-loss", "power-off", "standby":
		if hasPower {
			tx.put(pk, statekey.PowerOff)
		}
		fallthrough
	case "host-reset", "dc-cycle", "ac-cycle":
		if hasBoot {
			m.progress(tx, part, statekey.BootNone, tx.at)
		}
		if ev == "host-reset" { // a reset is no loss of power: the host still waits for its BIOS
			tx.quiet(part, evAsk)
		} else {
			tx.quiet(part)
		}
		if _, computer := m.hw.Computers[part]; computer {
			if tx.text(pk) != was.Text { // what is off already loses nothing
				m.countReset(tx, part)
			}
			tx.unread = append(tx.unread, part)
			m.interrupt(tx, m.installing(tx, part))
			tx.clear(statekey.Region(part, statekey.Halted))
		}
	case "power-on":
		if hasPower {
			tx.put(pk, statekey.PowerOn)
			if _, computer := m.hw.Computers[part]; computer { // it comes on with AC
				m.realiseChoices(tx, m.reach(part, ev), string(DCCycle))
				m.starts(tx, tx.at, part, backend.Start)
			}
		}
	}
}

// cut notes that the computer loses its power, where it has any.
func (m *Core) cut(tx *txn, computer string) {
	if tx.text(statekey.Region(computer, statekey.PowerRegion)) != statekey.PowerOff {
		tx.cut = append(tx.cut, computer)
	}
}

func (m *Core) countReset(tx *txn, computer string) {
	k := statekey.Region(computer, statekey.Resets)
	n, _ := strconv.ParseUint(tx.text(k), 10, 64)
	tx.put(k, strconv.FormatUint(n+1, 10))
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

// reach is every part a reset ev of computer reaches, whatever the part does with it: an AC cycle reaches the
// whole node, and another reset its computer's parts, charted below it or flashed by its controllers.
func (m *Core) reach(computer, ev string) []string {
	if ev == string(ACCycle) {
		return m.pl.parts
	}
	return append(m.below(nil, computer), m.pl.under[computer]...)
}

func (m *Core) below(out []string, part string) []string {
	for _, k := range m.pl.kids[part] {
		out = m.below(append(out, k), k)
	}
	return out
}

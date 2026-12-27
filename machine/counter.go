// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
)

// countPlan is one counter the table holds: its signal and place in order, its part, the text it resets to, the
// events that reset it as its part goes through them, and the controller it lives in, "" for the machine.
type countPlan struct {
	id      string
	at      int
	part    string
	zero    string
	resetOn []string
	lives   string
}

// lost is what every part goes through when AC is lost: its power, and with it a PERST, are gone.
var lost = []string{"ac-loss", "power-off", "perst"}

// counters plans the hardware's counter table on the compiled graph.
func (m *Core) counters() {
	for _, name := range slices.Sorted(maps.Keys(m.hw.Counters)) {
		r := m.hw.Counters[name]
		lives := r.Lives
		if lives == platform.InMachine {
			lives = ""
		}
		for i, id := range m.sig.order {
			if slices.ContainsFunc(r.Signals, func(p string) bool { ok, _ := path.Match(p, id); return ok }) {
				zero, _ := m.sig.graph.Zero(id)
				part, _, _ := strings.Cut(id, ".")
				m.sig.counts = append(m.sig.counts, countPlan{id: id, at: i, part: part, zero: zero,
					resetOn: r.ResetOn, lives: lives})
			}
		}
	}
}

// undergo is part, or every part that is fed where part is "", going through evs: each of its counters whose row names one
// resets, and its condition and the health it keeps end where the platform says one of them ends them.
func (m *Core) undergo(tx *txn, part string, evs ...string) {
	for _, c := range m.sig.counts {
		named := slices.ContainsFunc(evs, func(ev string) bool { return slices.Contains(c.resetOn, ev) })
		if (part == "" && !m.unfed(tx.lostFeeds, c.part) || c.part == part) && named {
			c.reset(tx)
		}
	}
	if _, comp := m.hw.Components[part]; comp || part == "" {
		m.heal(tx, part, evs)
	}
}

// ErrNeverCleared is a condition or a kept health ended by an event that a part carrying a health never goes through.
var ErrNeverCleared = errors.New("a health ended by an event no part carrying one goes through")

// clearings says whether each event the platform says ends a condition or a kept health reaches every part whose health the
// start gives.
func (m *Core) clearings(vals map[statekey.Key]Value) error {
	evs := slices.Concat(m.hw.Faults.ConditionClearedOn, m.hw.Faults.KeptClearedOn)
	if len(evs) == 0 {
		return nil
	}
	for _, p := range m.pl.parts {
		_, shown := vals[statekey.Region(p, statekey.HealthRegion)]
		if _, kept := vals[statekey.Region(p, statekey.KeptHealth)]; !shown && !kept {
			continue
		}
		through := m.hw.Through(p)
		if slices.ContainsFunc(evs, func(ev string) bool { return !slices.Contains(through, ev) }) {
			return fmt.Errorf("%w: %w", ErrConfig, ErrNeverCleared)
		}
	}
	return nil
}

// booted resets each counter living in controller, which its boot clears.
func (m *Core) booted(tx *txn, controller string) {
	for _, c := range m.sig.counts {
		if c.lives == controller {
			c.reset(tx)
		}
	}
}

// reset sets the count to zero, as readable as it was. A held count stays at its hold: the fault is what is read.
func (c countPlan) reset(tx *txn) {
	if _, held := tx.get(statekey.Held(c.id)); held {
		return
	}
	v, _ := tx.slot(c.at)
	tx.setSlot(c.at, cell{v: Value{Text: c.zero, Validity: v.Validity}})
}

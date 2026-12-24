// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/sineferro/tyto/platform"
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

// counters plans the hardware's counter table on the compiled graph, and says whether the machine can run it: every
// signal a row holds a counter held by no other row, every controller one it wires, and every event one its part can
// go through.
func (m *Core) counters() error {
	held := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(m.hw.Counters)) {
		r := m.hw.Counters[name]
		lives := r.Lives
		if lives == platform.InMachine {
			lives = ""
		} else if _, ok := m.hw.Wiring[lives]; !ok {
			return ErrConfig
		}
		for i, id := range m.sig.order {
			if !slices.ContainsFunc(r.Signals, func(p string) bool { ok, _ := path.Match(p, id); return ok }) {
				continue
			}
			zero, ok := m.sig.graph.Zero(id)
			if !ok || held[id] {
				return ErrConfig
			}
			held[id] = true
			part, _, _ := strings.Cut(id, ".")
			if slices.ContainsFunc(r.ResetOn, func(ev string) bool { return !slices.Contains(m.through(part), ev) }) {
				return fmt.Errorf("%w: %w", ErrConfig, ErrNeverReset)
			}
			count := countPlan{id: id, at: i, part: part, zero: zero, resetOn: r.ResetOn, lives: lives}
			m.sig.counts = append(m.sig.counts, count)
		}
	}
	return nil
}

// through is every event part can go through: a loss of AC, which takes its power, and an AC cycle, as every part
// can; what its chart takes of what is sent down it, or, with no chart, what the chart of the nearest board carrying it
// takes; a computer's own requests and resets; a component's reseat; and the reset of a controller that flashes it.
func (m *Core) through(part string) []string {
	out := []string{"ac-loss", "power-off", "ac-restore", string(ACCycle)}
	if _, ok := m.hw.Computers[part]; ok {
		out = append(out, requestWords...)
	}
	if _, ok := m.hw.Components[part]; ok {
		out = append(out, "reseat")
	}
	board := part
	for _, charted := m.hw.Statechart[board]; !charted && m.hw.Components[board].Board != ""; {
		board = m.hw.Components[board].Board
		_, charted = m.hw.Statechart[board]
	}
	out = append(out, m.taken(board, 0)...)
	for _, parts := range m.pl.flashes {
		if slices.Contains(parts, part) {
			out = append(out, string(ControllerReset))
		}
	}
	return out
}

// taken is what part takes, as its chart maps them, of the events sent down to it: the node's, and a computer's to
// what it holds, each as every part above it passed it on.
func (m *Core) taken(part string, depth int) []string {
	ch, ok := m.hw.Statechart[part]
	if !ok || depth > len(m.hw.Statechart) {
		return nil
	}
	sent := []string{"ac-loss", "ac-restore"}
	if ch.Parent != "" {
		sent = m.taken(ch.Parent, depth+1)
		if _, computer := m.hw.Computers[ch.Parent]; computer {
			sent = slices.Concat(sent, hostWords, []string{string(ACCycle)})
		}
	}
	var out []string
	for _, ev := range sent {
		act, ok := ch.ParentEvents[ev]
		if !ok {
			continue
		}
		if act != propagateWord {
			ev = act
		}
		out = append(out, ev)
	}
	return out
}

// undergo is part, or every part where part is "", going through evs: each of its counters whose row names one resets,
// and its condition and the health it keeps end where the platform says one of them ends them.
func (m *Core) undergo(tx *txn, part string, evs ...string) {
	for _, c := range m.sig.counts {
		named := slices.ContainsFunc(evs, func(ev string) bool { return slices.Contains(c.resetOn, ev) })
		if (part == "" || c.part == part) && named {
			c.reset(tx)
		}
	}
	if _, comp := m.hw.Components[part]; comp || part == "" {
		m.heal(tx, part, evs)
	}
}

// clearings says whether each event the platform says ends a condition or a kept health reaches every part that carries
// one, a part whose health the start gives; where the start gives none, it must reach some part, since a condition may
// give any part one.
func (m *Core) clearings(vals map[Key]Value) error {
	var healthy []string
	for _, p := range m.pl.parts {
		_, h := vals[Region(p, HealthRegion)]
		if _, k := vals[Region(p, KeptHealth)]; h || k {
			healthy = append(healthy, p)
		}
	}
	f := m.hw.Faults
	for _, ev := range slices.Concat(f.ConditionClearedOn, f.KeptClearedOn) {
		reaches := func(p string) bool { return slices.Contains(m.through(p), ev) }
		if healthy == nil && !slices.ContainsFunc(m.pl.parts, reaches) ||
			slices.ContainsFunc(healthy, func(p string) bool { return !reaches(p) }) {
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
	if _, held := tx.get(Held(c.id)); held {
		return
	}
	v, _ := tx.slot(c.at)
	tx.setSlot(c.at, cell{v: Value{Text: c.zero, Validity: v.Validity}})
}

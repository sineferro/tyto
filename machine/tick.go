// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"strings"
	"time"

	"github.com/sineferro/tyto/machine/signal"
)

var tickCause = Command{From: Source{Kind: Scheduler}, Act: Tick{}}

// signals compiles the hardware's signal graph into vals, the initial state, and says whether the machine can
// run it: every region an on term names must be a power region. A signal vals lacks starts not sampled.
func (m *Core) signals(vals map[Key]Value) bool {
	defs := make(map[string]string, len(m.hw.Signals))
	for id, s := range m.hw.Signals {
		defs[id] = s.From
	}
	g, err := signal.Compile(defs)
	if err != nil {
		return false
	}
	for _, r := range g.Regions() {
		if k, err := ParseKey(r); err != nil || m.pl.owner[k] == "" {
			return false
		}
	}
	m.graph, m.order, m.inputs = g, g.Order(), map[string][]string{}
	for _, id := range m.order {
		m.inputs[id] = g.Inputs(id)
		hold := Held(id)
		if hold.Class() == 0 {
			return false
		}
		m.pl.held[hold] = struct{}{}
		m.pl.holding[hold] = struct{}{}
		if _, ok := vals[Quantity(id)]; !ok {
			vals[Quantity(id)] = Value{Validity: NotSampled}
		}
	}
	tx := &txn{base: &view{vals: vals}, over: map[Key]cell{}}
	m.revalidate(tx)
	for k, c := range tx.over {
		vals[k] = c.v
	}
	m.next = m.clk.Now().Truncate(time.Second).Add(time.Second)
	return true
}

func (m *Core) ticking() bool { return len(m.order) > 0 }

func (m *Core) armTick() {
	if m.ticker != nil {
		m.ticker.Stop()
	}
	m.ticker = m.clk.AfterFunc(max(m.next.Sub(m.clk.Now()), time.Nanosecond), m.fire)
}

// tick samples every signal that may be sampled at the tick at, as one batch; commit takes the validity of
// the rest.
func (m *Core) tick(at, now time.Time) {
	tx := m.begin(at)
	valid := m.validities(tx, false)
	held := map[string]string{}
	for _, id := range m.order {
		if v, ok := tx.get(Held(id)); ok {
			held[id] = v.Text
		}
	}
	texts := m.graph.Tick(m.seed, at.Unix(), func(id string) bool { return valid[id] == Valid },
		func(region string) bool {
			k, err := ParseKey(region)
			t := tx.text(k)
			return err == nil && (t == PowerOn || t == Main)
		}, held)
	for _, id := range m.order {
		if valid[id] != Valid {
			continue
		}
		if text, ok := texts[id]; ok {
			tx.put(Quantity(id), text)
		} else {
			tx.set(Quantity(id), cell{v: Value{Text: tx.text(Quantity(id)), Validity: NotSampled}})
		}
	}
	m.commit(tx, tickCause, at, now)
}

// revalidate takes again the validity of every signal, as of what tx holds. A reading is sampled only at a
// tick, so between ticks a signal keeps its text, and one that may be sampled again is not sampled until then.
func (m *Core) revalidate(tx *txn) {
	valid := m.validities(tx, true)
	for _, id := range m.order {
		k, r := Quantity(id), valid[id]
		if v, _ := tx.get(k); v.Validity != r {
			tx.set(k, cell{v: Value{Text: v.Text, Validity: r}})
		}
	}
}

// validities is, by signal, why it cannot be sampled, or Valid when it can: its part is absent or unpowered, or
// it reads a signal that cannot be sampled. Between ticks a signal not valid already cannot become so.
func (m *Core) validities(tx *txn, between bool) map[string]Validity {
	out := make(map[string]Validity, len(m.order))
	for _, id := range m.order {
		r := m.own(tx, id)
		for _, in := range m.inputs[id] {
			if r == Valid && out[in] != Valid {
				r = out[in]
			}
		}
		if v, _ := tx.get(Quantity(id)); between && r == Valid && v.Validity != Valid {
			r = NotSampled
		}
		out[id] = r
	}
	return out
}

// own is whether a signal's part lets it be sampled: a part with no power region of its own is powered while
// the node has AC.
func (m *Core) own(tx *txn, id string) Validity {
	part, _, _ := strings.Cut(id, ".")
	if _, ok := tx.get(Faulted(part, FaultAbsent)); ok {
		return Absent
	}
	k := Region(part, PowerRegion)
	if _, ok := m.pl.owner[k]; ok && tx.text(k) != PowerOn || !ok && tx.text(UnitPower) == ACOff {
		return Unpowered
	}
	return Valid
}

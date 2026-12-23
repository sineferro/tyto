// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"strings"
	"time"

	"github.com/sineferro/tyto/machine/signal"
)

var tickCause = Command{From: Source{Kind: Scheduler}, Act: Tick{}}

// signals compiles the hardware's signal graph into vals, the initial state, and says whether the machine can
// run it: every region an on term names must be a power region, and every input a plain number. A signal vals lacks
// starts not sampled.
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
	m.graph, m.order = g, g.Order()
	n := len(m.order)
	m.sigIx, m.sigs = make(map[string]int, n), make([]sigPlan, n)
	m.lay = &layout{ix: make(map[Key]int, 3*n), keys: make([]Key, 3*n)}
	partIx := map[string]int{}
	for i, id := range m.order {
		m.sigIx[id] = i
		hold := Held(id)
		if hold.Class() == 0 {
			return false
		}
		m.pl.held[hold], m.pl.held[Biased(id)] = struct{}{}, struct{}{}
		m.pl.holding[hold], m.pl.offsets[Biased(id)] = id, id
		m.lay.keys[i], m.lay.keys[n+i], m.lay.keys[2*n+i] = Quantity(id), hold, Biased(id)
		m.lay.ix[Quantity(id)], m.lay.ix[hold], m.lay.ix[Biased(id)] = i, n+i, 2*n+i
		if _, ok := vals[Quantity(id)]; !ok {
			vals[Quantity(id)] = Value{Validity: NotSampled}
		}
		if s := m.hw.Signals[id]; s.Input {
			if _, fixed := signal.Fixed(s.From); fixed || !g.Takes(id, s.From) {
				return false
			}
			m.sigs[i].given = Input(id)
			m.pl.held[Input(id)] = struct{}{}
		}
		part, _, _ := strings.Cut(id, ".")
		p, ok := partIx[part]
		if !ok {
			p = len(m.parts)
			partIx[part] = p
			region := Region(part, PowerRegion)
			_, owned := m.pl.owner[region]
			m.parts = append(m.parts, partPlan{absent: Faulted(part, FaultAbsent), region: region, owned: owned})
		}
		m.sigs[i].part = p
		for _, in := range g.Inputs(id) {
			m.sigs[i].inputs = append(m.sigs[i].inputs, m.sigIx[in])
		}
	}
	tx := &txn{base: m.lay.view(0, vals)}
	m.revalidate(tx)
	for _, k := range tx.order {
		vals[k], _ = tx.get(k)
	}
	m.next = m.clk.Now().Truncate(time.Second).Add(time.Second)
	return true
}

// sigPlan is what a tick needs of one signal: its part, the places of the signals it reads, and where the value it is given
// from outside the machine is held, "" for a signal that is no input.
type sigPlan struct {
	part   int
	inputs []int
	given  Key
}

// partPlan is the keys that say whether a part's signals may be sampled.
type partPlan struct {
	absent, region Key
	owned          bool // whether the part has a power region of its own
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
	tx.order, tx.place = make([]Key, 0, len(m.order)), make([]int, 0, len(m.order))
	valid := m.validities(tx, false)
	var held, given, offset map[int]string
	n := len(m.order)
	for i := range n {
		if v, ok := tx.slot(n + i); ok {
			if held == nil {
				held = map[int]string{}
			}
			held[i] = v.Text
		}
		if v, ok := tx.slot(2*n + i); ok {
			if offset == nil {
				offset = map[int]string{}
			}
			offset[i] = v.Text
		}
		if k := m.sigs[i].given; k != "" {
			if v, ok := tx.get(k); ok {
				if given == nil {
					given = map[int]string{}
				}
				given[i] = v.Text
			}
		}
	}
	live, last := make([]bool, n), make([]string, n)
	for i, v := range valid {
		live[i] = v == Valid
		was, _ := tx.slot(i)
		last[i] = was.Text
	}
	texts := m.graph.Sample(m.seed, at.Unix(), live, func(region string) bool {
		k, err := ParseKey(region)
		t := tx.text(k)
		return err == nil && (t == PowerOn || t == Main)
	}, held, given, offset, last)
	for i, text := range texts {
		if valid[i] != Valid {
			continue
		}
		if text != "" {
			tx.setSlot(i, cell{v: Value{Text: text, Validity: Valid}})
		} else {
			v, _ := tx.slot(i)
			tx.setSlot(i, cell{v: Value{Text: v.Text, Validity: NotSampled}})
		}
	}
	m.commit(tx, tickCause, at, now)
}

// revalidate takes again the validity of every signal, as of what tx holds. A reading is sampled only at a
// tick, so between ticks a signal keeps its text, and one that may be sampled again is not sampled until then.
func (m *Core) revalidate(tx *txn) {
	valid := m.validities(tx, true)
	for i, r := range valid {
		if v, _ := tx.slot(i); v.Validity != r {
			tx.setSlot(i, cell{v: Value{Text: v.Text, Validity: r}})
		}
	}
}

// validities is, by place in order, why a signal cannot be sampled, or Valid when it can: its part is absent or unpowered, or
// it reads a signal that cannot be sampled. Between ticks a signal not valid already cannot become so.
func (m *Core) validities(tx *txn, between bool) []Validity {
	own := make([]Validity, len(m.parts))
	for p := range m.parts {
		own[p] = m.own(tx, p)
	}
	out := make([]Validity, len(m.order))
	for i, s := range m.sigs {
		r := own[s.part]
		for _, in := range s.inputs {
			if r == Valid && out[in] != Valid {
				r = out[in]
			}
		}
		if v, _ := tx.slot(i); between && r == Valid && v.Validity != Valid {
			r = NotSampled
		}
		out[i] = r
	}
	return out
}

// own is whether a part lets its signals be sampled: a part with no power region of its own is powered while
// the node has AC.
func (m *Core) own(tx *txn, part int) Validity {
	p := m.parts[part]
	if _, ok := tx.get(p.absent); ok {
		return Absent
	}
	if p.owned && tx.text(p.region) != PowerOn || !p.owned && tx.text(UnitPower) == ACOff {
		return Unpowered
	}
	return Valid
}

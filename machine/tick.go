// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine/signal"
)

var tickCause = Command{From: Source{Kind: Scheduler}, Act: Tick{}}

// signals plans the hardware's signal graph into vals, the initial state, and has every signal there read that may be sampled.
func (m *Core) signals(g *signal.Graph, vals map[statekey.Key]Value) {
	m.sig.graph, m.sig.order, m.sig.moving = g, g.Order(), g.Moving()
	n := len(m.sig.order)
	m.samples = samples{by: g.Sampler(), of: signal.Sampling{Live: make([]bool, n), Last: make([]string, n), On: m.lit}}
	m.sig.ix, m.sig.plans, m.sig.every = make(map[string]int, n), make([]sigPlan, n), make([]int, n)
	m.sig.lay = &layout{ix: make(map[statekey.Key]int, 3*n), keys: make([]statekey.Key, 3*n)}
	partIx := map[string]int{}
	for i, id := range m.sig.order {
		m.sig.ix[id], m.sig.every[i] = i, i
		hold := statekey.Held(id)
		m.pl.known[hold], m.pl.known[statekey.Biased(id)] = struct{}{}, struct{}{}
		m.pl.holding[hold], m.pl.offsets[statekey.Biased(id)] = id, id
		m.sig.lay.keys[i], m.sig.lay.keys[n+i], m.sig.lay.keys[2*n+i] = statekey.Quantity(id), hold, statekey.Biased(id)
		m.sig.lay.ix[statekey.Quantity(id)], m.sig.lay.ix[hold], m.sig.lay.ix[statekey.Biased(id)] = i, n+i, 2*n+i
		if _, ok := vals[statekey.Quantity(id)]; !ok {
			vals[statekey.Quantity(id)] = Value{Validity: NotSampled}
		}
		if s := m.hw.Signals[id]; s.Input {
			m.sig.plans[i].given = statekey.Input(id)
			m.pl.known[statekey.Input(id)] = struct{}{}
		}
		part, _, _ := strings.Cut(id, ".")
		p, ok := partIx[part]
		if !ok {
			p = len(m.sig.parts)
			partIx[part] = p
			region := statekey.Region(part, statekey.PowerRegion)
			_, owned := m.pl.owner[region]
			m.sig.parts = append(m.sig.parts, partPlan{absent: statekey.Faulted(part, statekey.FaultAbsent), region: region,
				owned: owned})
		}
		m.sig.plans[i].part = p
		m.sig.plans[i].inputs = g.Inputs(i)
	}
	m.head = m.sig.lay.view(0, vals)
	tx := &txn{base: m.head}
	m.revalidate(tx)
	now := m.clk.Now()
	m.open(tx, now)
	for _, k := range tx.order {
		vals[k], _ = tx.get(k)
	}
	m.sched.next = now.Truncate(time.Second).Add(time.Second)
}

// open samples, into the initial state, each signal that has no valid reading there and may be sampled, as the tick of now's
// second would. One that the state holds keeps its text, which those that read it take; so does a count, whatever its text, and
// one that the state lacks is at zero, for the first tick to count on from.
func (m *Core) open(tx *txn, now time.Time) {
	m.takeStock(tx)
	of := &m.samples.of
	for i, id := range m.sig.order {
		if _, held := of.Held[i]; held {
			continue
		}
		v, _ := tx.slot(i)
		if zero, counts := m.sig.graph.Zero(id); counts {
			of.Held[i] = cmp.Or(v.Text, zero)
		} else if m.sig.graph.Takes(id, v.Text) {
			of.Held[i] = v.Text
		}
	}
	of.Seed, of.At = m.seed, now.Unix()
	for i, text := range m.samples.by.Sample(*of) {
		if v, _ := tx.slot(i); v.Validity != Valid && text != "" {
			tx.setSlot(i, cell{v: Value{Text: text, Validity: Valid}})
		}
	}
}

// signals is the signal graph as the machine compiled it, which nothing changes once it is built.
type signals struct {
	graph  *signal.Graph
	order  []string       // the signals, in the order they are evaluated
	ix     map[string]int // by signal, its place in order
	plans  []sigPlan      // by place in order
	every  []int          // the places in order
	moving []int          // the places of the signals that can read anew with nothing but the tick changed
	parts  []partPlan
	lay    *layout // the slots: each signal's quantity at its place in order, its hold after them all, then its offset
	counts []countPlan
}

// samples is how the writer samples the signals, tick after tick.
type samples struct {
	by *signal.Sampler
	of signal.Sampling // what the last tick sampled from
	// same says whether the machine has done nothing since that tick, so that but for what moves the next samples as it did.
	same bool
}

// sigPlan is what a tick needs of one signal: its part, the places of the signals it reads, and where the value it is given
// from outside the machine is held, "" for a signal that is no input.
type sigPlan struct {
	part   int
	inputs []int
	given  statekey.Key
}

// partPlan is the keys that say whether a part's signals may be sampled.
type partPlan struct {
	absent, region statekey.Key
	owned          bool // whether the part has a power region of its own
}

func (m *Core) ticking() bool { return len(m.sig.order) > 0 }

func (m *Core) armTick() {
	if m.sched.ticker != nil {
		m.sched.ticker.Stop()
	}
	m.sched.ticker = m.clk.AfterFuncAt(m.sched.next, m.fire)
}

// lit says whether region, one a signal names, is on.
func (m *Core) lit(region string) bool {
	t := m.head.text(statekey.Key(region)) // signals has parsed every region a signal names
	return t == statekey.PowerOn || t == statekey.Main
}

// tick samples every signal that may be sampled at the tick at, as one batch; commit takes the validity of
// the rest. Straight after another tick it leaves out those that would read as they do.
func (m *Core) tick(at, now time.Time) {
	tx := m.begin(at)
	of, places := &m.samples.of, m.sig.moving
	if tx.again = m.samples.same; !tx.again {
		m.takeStock(tx)
		places = m.sig.every
	}
	for _, i := range places {
		was, _ := tx.slot(i)
		of.Last[i] = was.Text
	}
	of.Seed, of.At, of.Again = m.seed, at.Unix(), tx.again
	texts := m.samples.by.Sample(*of)
	for _, i := range places {
		if !of.Live[i] {
			continue
		}
		if texts[i] != "" {
			tx.setSlot(i, cell{v: Value{Text: texts[i], Validity: Valid}})
		} else {
			tx.setSlot(i, cell{v: Value{Text: of.Last[i], Validity: NotSampled}})
		}
	}
	m.commit(tx, tickCause, at, now)
}

// takeStock takes from tx what a tick samples from but for the tick itself: which signals may be sampled, and which are
// held, given or offset.
func (m *Core) takeStock(tx *txn) {
	of, n := &m.samples.of, len(m.sig.order)
	of.Held, of.Given, of.Offset = map[int]string{}, map[int]string{}, map[int]string{}
	for i, v := range m.validities(tx, false) {
		of.Live[i] = v == Valid
		if v, ok := tx.slot(n + i); ok {
			of.Held[i] = v.Text
		}
		if v, ok := tx.slot(2*n + i); ok {
			of.Offset[i] = v.Text
		}
		if k := m.sig.plans[i].given; k != "" {
			if v, ok := tx.get(k); ok {
				of.Given[i] = v.Text
			}
		}
	}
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
// The slice is tx's, until it takes them again.
func (m *Core) validities(tx *txn, between bool) []Validity {
	own := tx.own[:0]
	for p := range m.sig.parts {
		own = append(own, m.own(tx, p))
	}
	out := slices.Grow(tx.valid[:0], len(m.sig.order))
	for _, s := range m.sig.plans {
		r := own[s.part]
		for _, in := range s.inputs {
			if r == Valid && out[in] != Valid {
				r = out[in]
			}
		}
		if between && r == Valid {
			if v, _ := tx.slot(len(out)); v.Validity != Valid {
				r = NotSampled
			}
		}
		out = append(out, r)
	}
	tx.own, tx.valid = own, out
	return out
}

// own is whether a part lets its signals be sampled: a part with no power region of its own is powered while
// the node has AC.
func (m *Core) own(tx *txn, part int) Validity {
	p := m.sig.parts[part]
	if _, ok := tx.get(p.absent); ok {
		return Absent
	}
	if p.owned && tx.text(p.region) != statekey.PowerOn || !p.owned && tx.text(statekey.UnitPower) == statekey.ACOff {
		return Unpowered
	}
	return Valid
}

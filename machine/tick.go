// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine/heat"
	"github.com/sineferro/tyto/machine/signal"
)

var tickCause = Command{From: Source{Kind: Scheduler}, Act: Tick{}}

// signals plans the hardware's signal graph into vals, the initial state, and has every signal there read that may be sampled.
func (m *Core) signals(g *signal.Graph, dev *heat.Device, vals map[statekey.Key]Value) error {
	m.sig.graph, m.sig.order, m.sig.moving = g, g.Order(), g.Moving()
	n := len(m.sig.order)
	on := func(region string) bool { return lit(m.head.text(statekey.Key(region))) }
	past := func(limit string) bool { return m.sig.limits[limit].past(m.head) }
	m.samples = samples{by: g.Sampler(), of: signal.Sampling{Live: make([]bool, n), Last: make([]string, n), On: on, Past: past}}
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
			m.sig.parts = append(m.sig.parts, partPlan{id: part, absent: statekey.Faulted(part, statekey.FaultAbsent),
				region: region, owned: owned})
		}
		m.sig.plans[i].part, m.sig.plans[i].keeps = p, m.hw.KeepsReading(id)
	}
	if err := m.limitsOf(vals); err != nil {
		return err
	}
	m.head = m.sig.lay.view(0, vals)
	m.head.alarms = m.unarmed
	now := m.clk.Now()
	was := &txn{at: now, base: m.head, alarms: m.head.alarms}
	m.revalidate(was)
	m.judge(was, true) // a signal may go by what the readings that the machine starts with are past
	was.writeTo(vals)
	m.head = m.sig.lay.view(0, vals)
	m.head.alarms = m.unarmed
	if dev != nil {
		m.metals(dev)
		tx := &txn{base: m.head, alarms: m.head.alarms}
		m.revalidate(tx)
		m.open(tx, now, func(Value) bool { return true })
		if err := m.startMetal(tx); err != nil {
			return err
		}
	}
	tx := &txn{at: now, base: m.head, alarms: m.head.alarms}
	m.revalidate(tx)
	m.open(tx, now, func(Value) bool { return true })
	if dev != nil {
		m.tellEdge(tx, m.metal.told)
	}
	m.judge(tx, true)
	tx.writeTo(vals)
	m.sched.next = now.Truncate(time.Second).Add(time.Second)
	return nil
}

// open samples into tx each signal that has no valid reading there and may be sampled, as the tick of now's second would: a draw
// is of its second, so that the ticks after it draw as they would have without it. One whose value there keeps says is to stay
// keeps its text, which those that read it take; so does a count, whatever its text, and one that has none is at zero, for the
// next tick to count on from.
func (m *Core) open(tx *txn, now time.Time, keeps func(Value) bool) {
	m.samples.same = false // the next tick finds neither what it sampled from nor what it read as the last left them
	m.takeStock(tx)
	of := m.samples.of
	of.On = func(region string) bool { return lit(tx.text(statekey.Key(region))) }
	of.Past = func(limit string) bool { return m.sig.limits[limit].past(tx) }
	if tx.told != nil {
		of.Told = make(map[int]*signal.Told, len(tx.told))
		for i := range tx.told {
			of.Told[m.metal.tells[i]] = &tx.told[i]
		}
	}
	for i, id := range m.sig.order {
		if _, held := of.Held[i]; held {
			continue
		}
		v, _ := tx.slot(i)
		if zero, counts := m.sig.graph.Zero(id); counts {
			of.Held[i] = cmp.Or(v.Text, zero)
		} else if keeps(v) && m.sig.graph.Takes(id, v.Text) {
			of.Held[i] = v.Text
		}
	}
	of.Seed, of.At, of.Again = m.seed, now.Unix(), false
	for i, text := range m.samples.by.Sample(of) {
		if m.metal != nil && m.fresh(tx, i) {
			continue // it is as warm as the old one until the metal is renewed, once this is done
		}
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
	// the slots: each signal's quantity at its place in order, its hold after them all, then its offset, then the facts of limits
	lay     *layout
	counts  []countPlan
	limited []limited             // limit.go
	limits  map[string]*limitPlan // each of them, by <signal>.<limit>
	trips   []trip                // those that turn a computer off
}

// samples is how the writer samples the signals, tick after tick.
type samples struct {
	by *signal.Sampler
	of signal.Sampling // what the last tick sampled from
	// same says whether the machine has done nothing since that tick, so that but for what moves the next samples as it did.
	same bool
}

// sigPlan is what a tick needs of one signal: its part and where the value it is given
// from outside the machine is held, "" for a signal that is no input.
type sigPlan struct {
	part  int
	given statekey.Key
	keeps bool // whether it keeps its reading while its part is out
}

// partPlan is the keys that say whether a part's signals may be sampled.
type partPlan struct {
	id             string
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

// lit says whether a region at state is on, for a signal that names it; signals has parsed every region one names.
func lit(state string) bool { return state == statekey.PowerOn || state == statekey.Main }

// tick samples every signal that may be sampled at the tick at, as one batch; commit takes the validity of
// the rest. Straight after another tick it leaves out those that would read as they do.
func (m *Core) tick(at, now time.Time) {
	tx := m.begin(at)
	of, places := &m.samples.of, m.sig.moving
	if tx.again = m.samples.same; !tx.again {
		m.takeStock(tx)
		places = m.sig.every
	} else {
		m.takeLast(tx, places)
	}
	if m.metal != nil {
		m.goOn(tx)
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
	m.protect(at, now)
}

// takeLast takes from tx what the signals at places last read.
func (m *Core) takeLast(tx *txn, places []int) {
	for _, i := range places {
		was, _ := tx.slot(i)
		m.samples.of.Last[i] = was.Text
	}
}

// takeStock takes from tx what a tick samples from but for the tick itself: which signals may be sampled, which are held, given
// or offset, and what each last read.
func (m *Core) takeStock(tx *txn) {
	m.takeLast(tx, m.sig.every)
	of, n := &m.samples.of, len(m.sig.order)
	of.Held, of.Given, of.Offset = map[int]string{}, map[int]string{}, map[int]string{}
	for i, v := range m.validities(tx, false) {
		of.Live[i] = v == Valid
		if v, ok := tx.slot(n + i); ok {
			of.Held[i] = v.Text
		}
		if of.Live[i] && m.kept(tx, i) {
			of.Held[i] = of.Last[i]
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

// revalidate takes again the validity of every signal, as of what tx holds, and says whether any is back: one whose part was out
// or had no power, or that read one of such a part, and that may be sampled again, as may one of a part that is another now or is
// in again, whatever it read. A signal keeps its text, and one that may be sampled again is not sampled until it is.
func (m *Core) revalidate(tx *txn) (back bool) {
	valid := m.validities(tx, true)
	for i, r := range valid {
		v, _ := tx.slot(i)
		if r == Valid && m.fresh(tx, i) {
			r, back = NotSampled, true
		}
		if v.Validity != r {
			back = back || r == NotSampled && (v.Validity == Absent || v.Validity == Unpowered)
			tx.setSlot(i, cell{v: Value{Text: v.Text, Validity: r}})
		}
	}
	return back
}

// fresh says whether the signal at i in order is of a part that comes from outside in tx, so that no reading is of it yet.
func (m *Core) fresh(tx *txn, i int) bool {
	return tx.renewed != nil && slices.Contains(tx.renewed, m.sig.parts[m.sig.plans[i].part].id)
}

// validities is, by place in order, why a signal cannot be sampled, or Valid when it can: its part is absent or unpowered, or
// it needs a signal that cannot be sampled. Between ticks a signal not valid already cannot become so.
// The slice is tx's, until it takes them again.
func (m *Core) validities(tx *txn, between bool) []Validity {
	own := tx.own[:0]
	for p := range m.sig.parts {
		own = append(own, m.own(tx, p))
	}
	out := slices.Grow(tx.valid[:0], len(m.sig.order))
	missing := func(at int) bool { return out[at] != Valid }
	for i, s := range m.sig.plans {
		r := own[s.part]
		if v, _ := tx.slot(i); r == Absent && v.Validity == Valid && m.kept(tx, i) {
			out = append(out, Valid)
			continue
		}
		if r == Valid {
			if at, lacks := m.sig.graph.Lacks(i, missing); lacks {
				r = out[at]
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

// kept says whether the signal at i in order keeps what it last read as its part is out, which it does while the node has AC.
func (m *Core) kept(tx *txn, i int) bool {
	s := m.sig.plans[i]
	if !s.keeps || tx.text(statekey.UnitPower) == statekey.ACOff {
		return false
	}
	_, out := tx.get(m.sig.parts[s.part].absent)
	return out
}

// own is whether a part lets its signals be sampled: a part with no power region of its own is powered while
// the node has AC, and the part a feed.
func (m *Core) own(tx *txn, part int) Validity {
	p := m.sig.parts[part]
	if _, ok := tx.get(p.absent); ok {
		return Absent
	}
	if p.owned && tx.text(p.region) != statekey.PowerOn ||
		!p.owned && (tx.text(statekey.UnitPower) == statekey.ACOff || m.unfed(tx.lostFeeds, p.id)) {
		return Unpowered
	}
	return Valid
}

// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"maps"
	"strconv"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/internal/framing"
)

// baseline is what the hardware of the machine counts as having started with, by which a part is the first one or another. It is
// that of the start until a number is set up or taken as one. One is never changed in place.
type baseline struct {
	frozen bool // no longer set up: a computer has booted, or the operator said so
	// set are the numbers that it has in place of those of the start, or that the start has none for. A part whose Renewed is
	// among them came in place of the one of the start.
	set   map[statekey.Key]string
	parts Parts  // the parts with them
	seed  uint64 // what a new part's numbers are drawn by
}

// settledKey is held once the machine is no longer set up, for whoever follows its state: how often its numbers were taken as
// those of the start, "0" where a computer's first boot settled them as they were. It is a quantity as no region has the name.
var settledKey = statekey.Quantity(statekey.Unit + ".baseline")

// settles gives vals, a snapshot's, the key where setup does not say that the machine is set up yet: a snapshot of before there
// was one lacks it. It says whether vals can be of such a machine.
func settles(vals map[statekey.Key]Value, setup bool) bool {
	v, has := vals[settledKey]
	if setup {
		return !has
	}
	if !has {
		v = Value{Text: "0", Validity: Valid}
		vals[settledKey] = v
	}
	return v.Validity == Valid && (v.Text == "0" || countText(v.Text))
}

// same says whether b and o are one baseline, both of one machine.
func (b *baseline) same(o *baseline) bool { return b.frozen == o.frozen && maps.Equal(b.set, o.set) }

// baselineOf is the one of a machine of the seed with the numbers of set. A number that set lacks of a part that came in place of
// the start's is the one that such a part is given.
func (m *Core) baselineOf(frozen bool, set map[statekey.Key]string, seed uint64) *baseline {
	b := &baseline{frozen: frozen, set: set, parts: m.parts, seed: seed}
	if len(set) == 0 {
		return b
	}
	b.parts.begun = maps.Clone(m.parts.begun)
	for k, text := range set {
		if part, _ := m.parts.partOf(k); part != "" {
			b.parts.begun[k] = Value{Text: text, Validity: Valid}
		}
	}
	lacked := map[string][]statekey.Key{}
	for k := range m.parts.begun {
		part, _ := m.parts.partOf(k)
		if _, came := set[statekey.Region(part, statekey.Renewed)]; !came {
			continue
		}
		if _, has := set[k]; !has {
			lacked[part] = append(lacked[part], k)
		}
	}
	for part, ks := range lacked {
		m.parts.replaced(b.parts.begun, part, ks, seed)
	}
	return b
}

// rebase has the baseline of tx have these numbers too, and none in set that is the start's, but for a part that came in place.
func (m *Core) rebase(tx *txn, numbers map[statekey.Key]string) {
	set := map[statekey.Key]string{}
	maps.Copy(set, tx.first.set)
	maps.Copy(set, numbers)
	maps.DeleteFunc(set, func(k statekey.Key, text string) bool {
		part, _ := m.parts.partOf(k)
		_, came := set[statekey.Region(part, statekey.Renewed)]
		v, has := m.start.Value(k)
		return !came && has && v.Text == text
	})
	tx.first = m.baselineOf(tx.first.frozen, set, m.seed)
}

// freeze ends the time in which the machine is set up: a computer begins its POST.
func (t *txn) freeze() {
	if !t.first.frozen {
		first := *t.first
		first.frozen = true
		t.first = &first
		t.put(settledKey, "0")
	}
}

// replaced gives a part that vals has by its serial number, in place of the one of p, the numbers at the keys that it lacked.
func (p Parts) replaced(vals map[statekey.Key]Value, part string, lacked []statekey.Key, seed uint64) {
	key := framing.Seed([]byte(strconv.FormatUint(seed, 10)), "replace", vals[statekey.Serial(part)].Text)
	p.renumber(vals, part, lacked, renewal{key: key})
}

// Baseline takes the numbers that the machine's hardware has now, that of parts that are out included, as those that it started
// with, which the first serial number of a part then brings back. It changes none of them, and ends the time in which the
// machine is set up. Once that is over, by a computer's first boot or by a Baseline, only Again takes them anew.
type Baseline struct{ Again bool }

// BaselineFrozen is the constraint that refuses a Baseline without Again once the machine is no longer set up.
const BaselineFrozen = "baseline-frozen"

func (Baseline) form(*Core, Source) (scope, bool) { return scope{}, true }

func (a Baseline) do(m *Core, tx *txn, _ Source) Result {
	if tx.first.frozen && !a.Again {
		return refused(BaselineFrozen)
	}
	now := map[statekey.Key]string{}
	for _, part := range m.pl.parts {
		mark := statekey.Region(part, statekey.Renewed)
		if _, renewed := tx.get(mark); renewed {
			now[mark] = ""
			tx.drop(mark)
		}
	}
	for k, v := range tx.base.all() {
		part, _ := m.parts.partOf(k)
		if _, changed := tx.base.Value(Renumbered(k)); part != "" || changed && IsNumber(k) {
			now[k] = v.Text
		}
	}
	m.rebase(tx, now)
	tx.freeze()
	times, _ := strconv.ParseUint(tx.text(settledKey), 10, 64)
	tx.put(settledKey, strconv.FormatUint(times+1, 10))
	return Result{}
}

// Compared is the machine at one instant, as View is, beside the baseline that it had then and what was scheduled.
type Compared struct {
	Instant
	m     *Core
	view  *view
	first *baseline
	due   []pending
}

// Compared is the machine now.
func (m *Core) Compared() Compared {
	now := m.clk.Now()
	m.pub.mu.Lock() // so that no baseline is beside the state before it, or after it
	defer m.pub.mu.Unlock()
	v := m.pub.cur.Load()
	return Compared{stamped{v, now}, m, v, m.pub.first.Load(), m.pub.due}
}

// Crosses is what the signal of k would tell of what crosses the edge of the machine, "" where it has power or tells none.
func (c Compared) Crosses(k statekey.Key) string { return c.view.crosses[k] }

// State is every key that the machine held, in order.
func (c Compared) State() []Change { return c.view.state() }

// Numbered is as that of Core.
func (c Compared) Numbered() Parts { return c.m.numbered(c.view) }

// BaselineOf is the number that the machine's hardware counts as having started with at k, a part's or a place's. It has none for
// a place whose number was never changed and that no row binds: that is the capture's.
func (c Compared) BaselineOf(k statekey.Key) (string, bool) {
	if v, has := c.first.parts.begun[k]; has {
		return v.Text, true
	}
	if text, set := c.first.set[k]; set {
		return text, true
	}
	v, has := c.m.start.Value(k)
	return v.Text, has
}

// Frozen says whether the machine is no longer set up, so that a number that changes leaves its baseline.
func (c Compared) Frozen() bool { return c.first.frozen }

// FirstPart says whether the part that is in is the one of the baseline, and none that came in its place.
func (c Compared) FirstPart(part string) bool {
	_, renewed := c.view.Value(statekey.Region(part, statekey.Renewed))
	return !renewed
}

// StartPart says whether the part that is in is the one that the machine started with, which a baseline makes of no other.
func (c Compared) StartPart(part string) bool {
	_, came := c.first.set[statekey.Region(part, statekey.Renewed)]
	return !came && c.FirstPart(part)
}

// BaselineOf is as that of Compared, now. So are Frozen, FirstPart and StartPart.
func (m *Core) BaselineOf(k statekey.Key) (string, bool) { return m.Compared().BaselineOf(k) }
func (m *Core) Frozen() bool                             { return m.Compared().Frozen() }
func (m *Core) FirstPart(part string) bool               { return m.Compared().FirstPart(part) }
func (m *Core) StartPart(part string) bool               { return m.Compared().StartPart(part) }

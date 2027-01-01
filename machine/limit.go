// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/signal"
	"github.com/sineferro/roost/platform/statekey"
)

// ErrLimitNumber is a limit whose number the hardware leaves to the capture, and a start that has none for it, or a start that
// has another than the hardware.
var ErrLimitNumber = errors.New("a limit with no number, or with another than its hardware gives it")

// limited is a signal that has limits, by its place in order.
type limited struct {
	signal  string
	at      int
	rule    platform.LimitRule
	limits  []limitPlan // the mildest first, the lower ones before the upper
	tells   *Range      // what the sensors of the signal can tell, nil where none does
	derived *Derived    // nil for the limits of the hardware
}

// limitPlan is one limit of a signal. Its fact, the key that is there while the signal is past the threshold that the
// controller tells by, has a slot, and so has its metal, the key that is there while the metal goes by another number or
// hysteresis than that.
type limitPlan struct {
	word                string
	fact, number, metal statekey.Key
	slot, metalSlot     int
	stated              platform.LimitNumber
	text                string // the metal's number, which the start gives and nothing changes
	at                  int64  // and that in millionths
	hysteresis          int64  // and its hysteresis
	band                string // which this is the text of
}

// trip is a limit that takes the power of a computer.
type trip struct {
	limit    *limitPlan
	at       int // of the signal in order
	computer string
}

var mildest = []string{statekey.LowerCaution, statekey.LowerCritical, statekey.LowerFatal,
	statekey.UpperCaution, statekey.UpperCritical, statekey.UpperFatal}

// limitsOf plans the limits of the signals, whose facts have the slots of keys from the first free one on, and gives vals the
// numbers that the hardware states. A captured number has to be there.
func (m *Core) limitsOf(vals map[statekey.Key]Value) error {
	rules := m.hw.Limited()
	m.sig.limits = map[string]*limitPlan{}
	for i, id := range m.sig.order {
		l := limited{signal: id, at: i, rule: m.hw.Limits[rules[id]]}
		if rules[id] == "" {
			if l.derived = m.derived[id]; l.derived == nil {
				continue
			}
			l.rule = l.derived.Rule
		}
		rule := l.rule
		if r, told := m.ranges[id]; told {
			l.tells = &r
		}
		for _, word := range mildest {
			stated := rule.Number(word)
			if stated == (platform.LimitNumber{}) {
				continue
			}
			p := limitPlan{word: word, fact: statekey.Limit(id, word), number: statekey.LimitNumber(id, word),
				metal: statekey.MetalLimit(id, word), slot: len(m.sig.lay.keys),
				metalSlot: len(m.sig.lay.keys) + 1, stated: stated, band: l.band(statekey.HysteresisOf(word))}
			p.hysteresis, _, _ = signal.Number(p.band)
			if _, held := vals[p.number]; !held && !stated.Captured() {
				vals[p.number] = Value{Text: stated.Text, Validity: Valid}
			}
			var ok bool
			if p.at, ok = p.numberIn(vals); !ok {
				return ErrLimitNumber
			}
			p.text = vals[p.number].Text
			if v, held := vals[p.fact]; held { // a start that is past it has the reading alone
				if _, _, ok := statekey.Since(v.Text); !ok {
					vals[p.fact] = Value{Text: statekey.SinceText(m.clk.Now(), v.Text), Validity: v.Validity}
				}
			}
			m.sig.lay.ix[p.fact], m.sig.lay.ix[p.metal] = p.slot, p.metalSlot
			m.sig.lay.keys = append(m.sig.lay.keys, p.fact, p.metal)
			side := statekey.LimitHysteresis(id, statekey.HysteresisOf(word))
			for _, k := range []statekey.Key{p.fact, p.number, p.metal, side} {
				m.pl.known[k] = struct{}{}
			}
			l.limits = append(l.limits, p)
		}
		m.sig.limited = append(m.sig.limited, l)
		for j := range l.limits {
			p := &l.limits[j]
			m.sig.limits[id+"."+p.word] = p
			if c := rule.TurnsOff[p.word]; c != "" {
				m.sig.trips = append(m.sig.trips, trip{p, i, c})
			}
		}
	}
	return nil
}

// numberIn is the number that vals has for the limit, and whether it is one that the hardware lets it have.
func (p limitPlan) numberIn(vals map[statekey.Key]Value) (int64, bool) {
	v := vals[p.number]
	n, _, ok := signal.Number(v.Text)
	return n, ok && v.Validity == Valid && (p.stated.Captured() || n == p.stated.Value())
}

// reading is what a signal reads, in millionths, and whether it reads anything. A count that is wider than a number is past any
// limit.
func reading(v Value) (int64, bool) {
	if v.Validity != Valid || v.Text == "" {
		return 0, false
	}
	n, _, ok := signal.Number(v.Text)
	if !ok && strings.Trim(v.Text, "0123456789") == "" {
		return signal.Max + 1, true
	}
	return n, ok
}

// slots are a view, or a transaction over one.
type slots interface {
	slot(i int) (Value, bool)
	get(k statekey.Key) (Value, bool)
}

// past says whether the reading is past the number that the metal has for the limit, whatever the controller tells by.
func (p *limitPlan) past(in slots) bool {
	if v, other := in.slot(p.metalSlot); other {
		_, is := statekey.Metal(v.Text)
		return is
	}
	_, is := in.slot(p.slot)
	return is
}

// told is what the controller holds the reading to, in millionths, and whether it does.
func (p *limitPlan) told(l *limited, in slots) (at, hysteresis int64, held bool) {
	if _, other := in.slot(p.metalSlot); !other {
		return p.at, p.hysteresis, true
	}
	v, _ := in.get(p.number)
	at, _, held = signal.Number(v.Text)
	hysteresis = p.hysteresis
	if v, given := in.get(statekey.LimitHysteresis(l.signal, statekey.HysteresisOf(p.word))); given {
		hysteresis, _, _ = signal.Number(v.Text)
	}
	return at, hysteresis, held
}

// judge has tx hold the limits that the signals are past as it leaves them: of all signals, or, on the writer, of those alone
// that it changed or whose thresholds it did. It says whether that changed any.
func (m *Core) judge(tx *txn, all bool) (crossed bool) {
	if tx.slots == nil && !all {
		return false
	}
	for i := range m.sig.limited {
		l := &m.sig.limited[i]
		read := all || tx.slots[l.at].set
		if !read && !l.rethought(tx) {
			continue
		}
		v, _ := tx.slot(l.at)
		if was, _ := tx.base.slot(l.at); !all && was == v && !l.rethought(tx) {
			continue
		}
		var n int64
		sampled, reads := false, v.Validity == Valid
		if !all && read && reads { // most are as they were sampled a moment ago, which spares reading the text
			n, sampled = m.samples.by.Wrote(l.at, v.Text)
		}
		if !sampled {
			n, reads = reading(v)
		}
		if l.stands(tx, n, reads) {
			continue
		}
		crossed = true
		back := Value{}
		if reads {
			back = v
		}
		for j := range slices.Backward(l.limits) {
			p := &l.limits[j]
			if _, stood := tx.slot(p.slot); stood && !p.passed(l, tx, n, reads, true) {
				tx.setSlot(p.slot, cell{v: back, gone: true})
			}
		}
		for j := range l.limits {
			p := &l.limits[j]
			if _, stood := tx.slot(p.slot); !stood && p.passed(l, tx, n, reads, false) {
				tx.setSlot(p.slot, cell{v: Value{Text: statekey.SinceText(tx.at, v.Text), Validity: Valid}})
			}
			if _, other := tx.slot(p.metalSlot); other {
				tx.setSlot(p.metalSlot, cell{v: p.metalValue(p.metalPassed(l, n, reads, p.past(tx)))})
			}
		}
	}
	return crossed
}

// stands says whether tx has the limits of l that are passed at n already.
func (l *limited) stands(tx *txn, n int64, reads bool) bool {
	for j := range l.limits {
		p := &l.limits[j]
		if _, stood := tx.slot(p.slot); stood != p.passed(l, tx, n, reads, stood) {
			return false
		}
		if past := p.past(tx); past != p.metalPassed(l, n, reads, past) {
			return false
		}
	}
	return true
}

// passed says whether n is past what the controller holds the reading to, and metalPassed what the metal does.
func (p *limitPlan) passed(l *limited, in slots, n int64, reads, stood bool) bool {
	at, hysteresis, held := p.told(l, in)
	return held && reads && l.beyond(p, n, at, hysteresis, stood)
}

func (p *limitPlan) metalPassed(l *limited, n int64, reads, stood bool) bool {
	return reads && l.beyond(p, n, p.at, p.hysteresis, stood)
}

func (p *limitPlan) metalValue(past bool) Value {
	return Value{Text: statekey.MetalText(p.text, past), Validity: Valid}
}

// renumberLimits gives vals, a snapshot's, the numbers that the machine judges by. One of another level may have others: what is
// past such a limit is then forgotten, to be judged anew, as is what does not say since when. The thresholds that somebody
// changed stay, but for those of a signal that would be out of order with the numbers of this level.
func (m *Core) renumberLimits(vals map[statekey.Key]Value) {
	for i := range m.sig.limited {
		l := &m.sig.limited[i]
		m.rethink(l, vals)
		for _, p := range l.limits {
			if _, other := vals[p.metal]; !other {
				if at, ok := p.numberIn(vals); !ok || at != p.at {
					delete(vals, p.fact)
				}
				vals[p.number], _ = m.start.Value(p.number)
			}
			if _, _, ok := statekey.Since(vals[p.fact].Text); !ok {
				delete(vals, p.fact)
			}
		}
	}
}

// protect takes the power of each computer that a limit which is passed turns off, as a protection circuit does: at once, and
// whatever guards and constrains a request. It leaves one that is off as it is.
func (m *Core) protect(at, now time.Time) {
	var hot []string
	for _, t := range m.sig.trips {
		if t.limit.past(m.head) && !m.kept(&txn{base: m.head, alarms: m.head.alarms}, t.at) {
			hot = append(hot, t.computer)
		}
	}
	slices.Sort(hot)
	for _, c := range slices.Compact(hot) {
		off := m.head.text(statekey.Region(c, statekey.PowerRegion)) == statekey.PowerOff
		if off && requestIn(m.sched.due, c) < 0 {
			continue
		}
		tx, act := m.begin(at), Power{Computer: c, Op: Off}
		m.told(tx, c, noteForget) // its guest may be going down to start again
		if off {
			m.power(tx, at, act, true) // it stays so, in the middle of a cycle
		} else {
			m.end(tx, at, c, "power-off")
		}
		m.relink(tx)
		m.commit(tx, Command{From: Source{Kind: Scheduler}, Act: act}, at, now)
	}
}

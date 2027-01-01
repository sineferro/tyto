// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/signal"
	"github.com/sineferro/roost/platform/statekey"
)

// LimitOrder is the constraint that refuses thresholds that are out of order, or so near to one another that no reading would be
// back from both.
const LimitOrder = "limit-order"

// LimitRange is the constraint that refuses a threshold or a hysteresis that no sensor of the signal can tell, and a hysteresis
// so wide that no reading would be back.
const LimitRange = "limit-range"

// Range is from the lowest to the highest number that a signal's sensors can tell, in millionths, and the widest hysteresis, 0
// where none of them tells one.
type Range struct{ Low, High, Hysteresis int64 }

// SetThresholds changes the thresholds of one signal, all at once or none: each number by the word of its limit, "" to take the
// threshold out until it is set again, and a hysteresis by statekey.UpperHysteresis or LowerHysteresis. What the reading is then
// past, or no longer, is told at once. What a limit does to the machine goes by the metal's number, which nothing changes.
type SetThresholds struct {
	Signal  string
	Numbers map[string]string
}

func (a SetThresholds) form(m *Core, _ Source) (scope, bool) {
	l := m.limitedBy(a.Signal)
	if l == nil || len(a.Numbers) == 0 {
		return scope{}, false
	}
	for word, text := range a.Numbers {
		n, _, ok := signal.Number(text)
		if !l.has(word) || !ok && (text != "" || isHysteresis(word)) || isHysteresis(word) && n < 0 {
			return scope{}, false
		}
	}
	return scope{sensors: true}, true
}

func (a SetThresholds) do(m *Core, tx *txn, _ Source) Result {
	l := m.limitedBy(a.Signal)
	held := l.thresholds(tx.get)
	was := maps.Clone(held)
	for word, text := range a.Numbers {
		held[word] = plain(text)
	}
	r := l.hold(tx, held)
	if r.Outcome != Refused {
		return r
	}
	// At fault is the number without which the others would do, or else any.
	words := slices.Sorted(maps.Keys(a.Numbers))
	at := slices.IndexFunc(words, func(word string) bool {
		without := maps.Clone(held)
		without[word] = was[word]
		return l.refusal(without) == ""
	})
	r.At = statekey.LimitNumber(l.signal, words[max(at, 0)])
	return r
}

// plain is the one form in which a number that is given is held, "" for none.
func plain(text string) string {
	n, _, ok := signal.Number(text)
	if !ok {
		return ""
	}
	return strconv.FormatFloat(float64(n)/signal.Unit, 'f', -1, 64) // exact, as no number has over 15 digits
}

// ClearThresholds gives back what the hardware or the capture has for one limit or hysteresis of a signal, by its word, for
// all of them where Limit is "", or of every signal where Signal is "" too.
type ClearThresholds struct{ Signal, Limit string }

func (a ClearThresholds) form(m *Core, from Source) (scope, bool) {
	if a.Signal == "" { // from a controller, the one that they are of alone
		return scope{sensors: from.ID == m.keeper}, a.Limit == ""
	}
	l := m.limitedBy(a.Signal)
	return scope{sensors: true}, l != nil && (a.Limit == "" || l.has(a.Limit))
}

func (a ClearThresholds) do(m *Core, tx *txn, _ Source) Result {
	if a.Signal == "" {
		m.forgetThresholds(tx)
		return Result{}
	}
	l := m.limitedBy(a.Signal)
	if a.Limit == "" {
		return l.hold(tx, l.first())
	}
	held := l.thresholds(tx.get)
	held[a.Limit] = l.first()[a.Limit]
	return l.hold(tx, held)
}

// forgetVolatile has the controller that the thresholds are of forget them, where it keeps none without power.
func (m *Core) forgetVolatile(tx *txn) {
	if m.hw.VolatileThresholds() {
		m.forgetThresholds(tx)
	}
}

func (m *Core) forgetThresholds(tx *txn) {
	for i := range m.sig.limited {
		l := &m.sig.limited[i]
		l.hold(tx, l.first())
	}
}

// ThresholdsChanged says whether some threshold of a machine, as it is in s, is another than the metal's.
func ThresholdsChanged(s Instant) bool {
	v, is := s.(stamped)
	return is && slices.ContainsFunc(v.lay.keys, func(k statekey.Key) bool {
		_, held := v.Value(k)
		return held && k.Class() == statekey.MetalLimitKey
	})
}

func isHysteresis(word string) bool {
	return word == statekey.UpperHysteresis || word == statekey.LowerHysteresis
}

// limitedBy is the plan of the limits of a signal, nil for one that has none.
func (m *Core) limitedBy(id string) *limited {
	i := slices.IndexFunc(m.sig.limited, func(l limited) bool { return l.signal == id })
	if i < 0 {
		return nil
	}
	return &m.sig.limited[i]
}

// has says whether word is of a limit of the signal, or of the hysteresis of one.
func (l *limited) has(word string) bool {
	return slices.ContainsFunc(l.limits, func(p limitPlan) bool {
		return word == p.word || word == statekey.HysteresisOf(p.word)
	})
}

// first are the thresholds that the signal has while nobody changed one, in the form of SetThresholds.
func (l *limited) first() map[string]string {
	out := map[string]string{}
	for _, p := range l.limits {
		out[p.word] = p.text
		out[statekey.HysteresisOf(p.word)] = p.band
	}
	return out
}

// thresholds are those that the signal has by get.
func (l *limited) thresholds(get func(statekey.Key) (Value, bool)) map[string]string {
	out := l.first()
	for word := range out {
		if v, held := get(statekey.LimitNumber(l.signal, word)); held {
			out[word] = v.Text
		}
	}
	return out
}

// refusal is the constraint that refuses these thresholds, "" for none. What the metal has is never out of range.
func (l *limited) refusal(held map[string]string) string {
	first := l.first()
	if l.derived != nil && maps.EqualFunc(held, first, sameNumber) {
		return ""
	}
	for i := range l.limits {
		p := &l.limits[i]
		side := statekey.HysteresisOf(p.word)
		n, _, is := signal.Number(held[p.word])
		if l.tells != nil && is && !sameNumber(held[p.word], p.text) && (n < l.tells.Low || n > l.tells.High) {
			return LimitRange
		}
		if h, _, _ := signal.Number(held[side]); !sameNumber(held[side], first[side]) && (l.derived != nil && l.derived.Uneven ||
			l.tells != nil && l.tells.Hysteresis > 0 && h > l.tells.Hysteresis || is && !l.ends(side, n, h)) {
			return LimitRange
		}
	}
	if !l.ordered(held) {
		return LimitOrder
	}
	return ""
}

// ends says whether some reading is back from a limit of a side at n by more than the hysteresis: one that a sensor can tell, or
// where none tells the signal, one above zero of a limit that is.
func (l *limited) ends(side string, n, hysteresis int64) bool {
	low, high := int64(-signal.Max), int64(signal.Max)
	if l.tells != nil {
		low, high = l.tells.Low, l.tells.High
	} else if n > 0 {
		low = 0
	}
	if (side == statekey.UpperHysteresis) != l.falls() {
		return n-hysteresis > low
	}
	return n+hysteresis < high
}

// ordered says whether the thresholds are in order.
func (l *limited) ordered(held map[string]string) bool {
	r := l.rule
	r.Hysteresis = platform.LimitNumber{}
	for _, side := range []string{statekey.UpperHysteresis, statekey.LowerHysteresis} {
		if h := (platform.LimitNumber{Text: held[side]}); h.Value() > r.Hysteresis.Value() {
			r.Hysteresis = h
		}
	}
	_, why := r.Disorder(func(s platform.StatedLimit) (int64, bool) {
		n, _, ok := signal.Number(held[s.Limit])
		if l.falls() {
			n = -n // the upper limits are the lesser numbers
		}
		return n, ok
	})
	return why == ""
}

// other says whether held has another number or hysteresis for the limit than the metal.
func (p *limitPlan) other(l *limited, held map[string]string) bool {
	side := statekey.HysteresisOf(p.word)
	return !sameNumber(held[p.word], p.text) || !sameNumber(held[side], l.first()[side])
}

// hold has tx hold these thresholds of the signal. Every limit that they are of is set, so that it is judged by them.
func (l *limited) hold(tx *txn, held map[string]string) Result {
	if why := l.refusal(held); why != "" {
		return refused(why)
	}
	reading, _ := tx.slot(l.at)
	first := l.first()
	for i := range l.limits {
		p := &l.limits[i]
		_, was := tx.slot(p.metalSlot)
		past := p.past(tx)
		text := held[p.word]
		if sameNumber(text, p.text) {
			text = p.text
		}
		switch is := p.other(l, held); {
		case is:
			tx.setSlot(p.metalSlot, cell{v: p.metalValue(past)})
		case was: // from here on what is told is by the metal's fact again
			tx.setSlot(p.metalSlot, cell{gone: true})
			if _, told := tx.slot(p.slot); told && !past {
				tx.setSlot(p.slot, cell{v: reading, gone: true})
			} else if past && !told {
				tx.setSlot(p.slot, cell{v: Value{Text: statekey.SinceText(tx.at, reading.Text), Validity: Valid}})
			}
		default:
			continue
		}
		tx.put(p.number, text)
		side := statekey.HysteresisOf(p.word)
		if k := statekey.LimitHysteresis(l.signal, side); !sameNumber(held[side], first[side]) {
			tx.put(k, held[side])
		} else {
			tx.clear(k)
		}
	}
	return Result{}
}

// rethought says whether tx set a threshold of the signal.
func (l *limited) rethought(tx *txn) bool {
	return slices.ContainsFunc(l.limits, func(p limitPlan) bool { return tx.slots[p.metalSlot].set })
}

// rethink gives vals, a snapshot's, the thresholds of the signal that somebody changed over the numbers of this machine, which
// may be of another level than the snapshot: the number of a limit is a changed one where it is not the metal's of then.
func (m *Core) rethink(l *limited, vals map[statekey.Key]Value) {
	held := l.first()
	for word := range held {
		k := statekey.LimitNumber(l.signal, word)
		v, has := vals[k]
		is, _, number := signal.Number(v.Text)
		if isHysteresis(word) {
			if delete(vals, k); has && number && is >= 0 {
				held[word] = plain(v.Text)
			}
			continue
		}
		metal, other := vals[statekey.MetalLimit(l.signal, word)]
		first, _ := statekey.Metal(metal.Text)
		if other && has && (number || v.Text == "") && !sameNumber(v.Text, first) {
			held[word] = plain(v.Text)
		}
	}
	if l.refusal(held) != "" {
		held = l.first()
	}
	for _, p := range l.limits {
		was, marked := vals[p.metal]
		other := p.other(l, held)
		if !marked && !other {
			continue
		}
		if !sameNumber(vals[p.number].Text, held[p.word]) {
			delete(vals, p.fact)
		}
		vals[p.number] = Value{Text: held[p.word], Validity: Valid}
		if delete(vals, p.metal); !other {
			continue
		}
		first, past := statekey.Metal(was.Text)
		vals[p.metal] = p.metalValue(past && sameNumber(first, p.text))
		side := statekey.HysteresisOf(p.word)
		if !sameNumber(held[side], l.first()[side]) {
			vals[statekey.LimitHysteresis(l.signal, side)] = Value{Text: held[side], Validity: Valid}
		}
	}
}

// dropMetals takes from vals, a snapshot's, the thresholds of limits that this machine does not have. Of a signal with no
// limits in the hardware, which has those of a record at one level and not at another, it takes all else of them too.
func (m *Core) dropMetals(vals map[statekey.Key]Value) {
	for k := range vals {
		if _, known := m.pl.known[k]; known {
			continue
		}
		if m.ofRecord(k) {
			delete(vals, k)
		}
		if k.Class() != statekey.MetalLimitKey {
			continue
		}
		delete(vals, k)
		delete(vals, statekey.LimitNumber(k.Owner(), k.Name()))
		h := statekey.LimitHysteresis(k.Owner(), statekey.HysteresisOf(k.Name()))
		if _, known := m.pl.known[h]; !known {
			delete(vals, h)
		}
	}
}

// ofRecord says whether k is a fact or a number of a limit that only a record can give a signal.
func (m *Core) ofRecord(k statekey.Key) bool {
	id := k.Owner()
	switch k.Class() {
	case statekey.LimitKey:
	case statekey.QuantityKey:
		var word string
		if id, word, _ = cutLast(k.Name()); !isHysteresis(word) && !slices.Contains(statekey.Limits, word) {
			return false
		}
	default:
		return false
	}
	_, is := m.hw.Signals[id]
	_, limited := m.hw.LimitsOf(id)
	return is && !limited
}

func cutLast(name string) (before, after string, found bool) {
	i := strings.LastIndexByte(name, '.')
	if i < 0 {
		return name, "", false
	}
	return name[:i], name[i+1:], true
}

// sameNumber says whether two texts are one number, or both none.
func sameNumber(a, b string) bool {
	x, _, isX := signal.Number(a)
	y, _, isY := signal.Number(b)
	return isX == isY && x == y
}

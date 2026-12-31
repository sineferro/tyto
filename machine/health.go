// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"iter"
	"maps"
	"slices"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
)

// Unrolled are the parts whose health an alarm of the platform may worsen and that the rollup of the only computer is not
// of, sorted: none where the machine has several computers, or none.
func (m *Core) Unrolled() []string {
	if len(m.hw.Computers) != 1 {
		return nil
	}
	var out []string
	for _, r := range m.hl.rolls {
		if _, computer := m.hw.Computers[r.key.Owner()]; computer {
			out = slices.DeleteFunc(m.hw.Rated(), func(owner string) bool { return slices.Contains(r.of, owner) })
		}
	}
	return out
}

// Unlike is a health or a rollup that the machine was started with and that the alarms of its hardware do not give.
type Unlike struct {
	Key          statekey.Key
	Shown, Given string
	// By are the names of the alarms that give a health worse than the one shown, or for a rollup the parts and computers that
	// have it; none where the one shown is the worse. That one then stands as a cause of its own: it is the condition of a part
	// or a computer, and of a rollup the least that it is.
	By []string
	// Off says that the health shown is no such cause, as alarms that are off would give it, or a worse one.
	Off bool
}

// Unlike are the healths and rollups that the machine was started with and its alarms do not give, in the order of their owners,
// the rollups last.
func (m *Core) Unlike() []Unlike { return m.hl.unlike }

// healths is how the machine works out the rollups, which are there where an alarm of the platform gives a health.
type healths struct {
	rolls  []roll
	unlike []Unlike
}

// roll is a rollup and the parts and computers whose healths it is the worst of. It is no better than least, which the start
// showed where that was worse: of something that the hardware does not have, so that nothing ends it.
type roll struct {
	key   statekey.Key
	of    []string
	least string
}

// planHealth plans the healths that alarms may give, and the rollups.
func (m *Core) planHealth() {
	m.healthy = map[string]struct{}{}
	for _, owner := range slices.Concat(m.pl.parts, slices.Collect(maps.Keys(m.hw.Computers))) {
		m.healthy[owner] = struct{}{}
		m.pl.known[statekey.Region(owner, statekey.Condition)] = struct{}{}
		m.pl.known[statekey.Region(owner, statekey.HealthRegion)] = struct{}{}
	}
	if len(m.hw.Rated()) == 0 {
		return
	}
	var h healths
	computers := slices.Sorted(maps.Keys(m.hw.Computers))
	add := func(owner string, of []string) {
		slices.Sort(of)
		k := statekey.Region(owner, statekey.HealthRollup)
		m.pl.known[k] = struct{}{}
		h.rolls = append(h.rolls, roll{key: k, of: slices.Compact(of)})
	}
	for _, p := range m.pl.parts {
		add(p, m.seated(nil, p))
	}
	for _, c := range computers {
		of := []string{c}
		for _, p := range m.reach(c, "") {
			of = m.seated(of, p)
		}
		add(c, of)
	}
	add(statekey.Unit, slices.Concat(computers, m.pl.parts))
	m.hl = h
}

// worse is the worse of two healths, of which one that is empty is OK.
func worse(a, b string) string {
	return statekey.Healths[max(slices.Index(statekey.Healths, a), slices.Index(statekey.Healths, b), 0)]
}

type getter = func(statekey.Key) (Value, bool)

// caused is, by its owner, the worst health that the alarms give of which facts are the keys that are held while they stand.
func (t *alarmTable) caused(facts iter.Seq[statekey.Key]) map[string]string {
	out := map[string]string{}
	for k := range facts {
		if a, there := t.named(k.Owner()); there {
			if owner := a.Worsens(statekey.Key(k.Name())); owner != "" {
				out[owner] = worse(out[owner], a.Health.Is)
			}
		}
	}
	return out
}

// standing are the keys of the alarms that stand in what t leaves.
func (t *txn) standing() iter.Seq[statekey.Key] {
	return func(yield func(statekey.Key) bool) {
		for k := range t.base.stand {
			if _, set := t.over[k]; !set && !yield(k) {
				return
			}
		}
		for k, c := range t.over {
			if !c.gone && k.Class() == statekey.AlarmKey && !yield(k) {
				return
			}
		}
	}
}

// rolled is the worst health, in the state that get reads, of what r is of, but for the parts that are out.
func (r roll) rolled(get getter) string {
	worst := worse(r.least, "")
	for _, o := range r.of {
		if _, out := get(statekey.Faulted(o, statekey.FaultAbsent)); !out {
			v, _ := get(statekey.Region(o, statekey.HealthRegion))
			worst = worse(worst, v.Text)
		}
	}
	return worst
}

// rates says whether tx changed anything that a health or a rollup is worked out from.
func (t *txn) rates() bool {
	for k := range t.over {
		p := k.Parts()
		if p.Class == statekey.AlarmKey || platform.IsHealth(k) || p.Class == statekey.FaultKey &&
			p.Name == statekey.FaultAbsent {
			return true
		}
	}
	return false
}

// updateHealth has tx hold the healths and the rollups that what it leaves gives. The health a part keeps rises with its health,
// and is the same again for the parts of unkept.
func (m *Core) updateHealth(tx *txn) {
	caused := tx.alarms.caused(tx.standing())
	for _, owner := range tx.alarms.rated {
		k, kept := statekey.Region(owner, statekey.HealthRegion), statekey.Region(owner, statekey.KeptHealth)
		is := worse(tx.text(statekey.Region(owner, statekey.Condition)), caused[owner])
		if tx.text(k) != is {
			tx.put(k, is)
			if was := tx.text(kept); m.isPart(owner) && is != worse(was, statekey.HealthOK) && worse(is, was) == is {
				tx.put(kept, is)
			}
		}
		if was, ok := tx.get(kept); ok && slices.Contains(tx.unkept, owner) && was.Text != is {
			tx.put(kept, is)
		}
	}
	for _, owner := range slices.Sorted(maps.Keys(tx.withdrawn)) {
		kept, is := statekey.Region(owner, statekey.KeptHealth), worse(tx.text(statekey.Region(owner, statekey.HealthRegion)), "")
		was, ok := tx.get(kept)
		if !ok || worse(was.Text, tx.withdrawn[owner]) != tx.withdrawn[owner] {
			continue
		}
		if _, had := m.start.Value(kept); had || is != statekey.HealthOK || tx.alarms.isRated(owner) {
			tx.put(kept, is)
		} else {
			tx.clear(kept)
		}
	}
	for _, r := range m.hl.rolls {
		if is := r.rolled(tx.get); tx.text(r.key) != is {
			tx.put(r.key, is)
		}
	}
}

// startHealth gives a start the conditions, healths and rollups that it leaves out, and its alarms' healths in place of better
// ones. A health that it shows worse than the alarms give, were they all on, is one that somebody gave, and so the condition.
func (m *Core) startHealth(vals map[statekey.Key]Value) {
	h := &m.hl
	get := func(k statekey.Key) (Value, bool) { v, ok := vals[k]; return v, ok }
	// settle has k hold is, which the alarms give, or the health it shows where that is worse than wouldBe, which they give with
	// every one of them on.
	settle := func(k statekey.Key, is, wouldBe string, by func() []string) (lasts bool) {
		v, ok := vals[k]
		lasts = worse(v.Text, wouldBe) != wouldBe
		if ok && v.Text != is {
			u := Unlike{Key: k, Shown: v.Text, Given: is, Off: !lasts && worse(v.Text, is) != is}
			if worse(v.Text, is) == is {
				u.By = by()
			}
			h.unlike = append(h.unlike, u)
		}
		if lasts {
			is = v.Text
		}
		vals[k] = Value{Text: is, Validity: Valid}
		return lasts
	}
	caused, would := m.head.alarms.caused(maps.Keys(vals)), m.startCauses(vals)
	wouldHave := map[string]string{} // by part and computer, the health with every alarm on
	for _, owner := range m.head.alarms.rated {
		k, condition := statekey.Region(owner, statekey.HealthRegion), statekey.Region(owner, statekey.Condition)
		given := worse(vals[condition].Text, "")
		is := worse(given, caused[owner])
		wouldHave[owner] = worse(worse(given, would[owner]), vals[k].Text)
		if settle(k, is, worse(given, would[owner]), func() []string { return m.causing(vals, owner, is) }) {
			given = vals[k].Text
		}
		vals[condition] = Value{Text: given, Validity: Valid}
	}
	for i := range h.rolls {
		r := &h.rolls[i]
		wouldBe := r.rolled(func(k statekey.Key) (Value, bool) {
			if health, rated := wouldHave[k.Owner()]; rated && k.Name() == statekey.HealthRegion {
				return Value{Text: health, Validity: Valid}, true
			}
			return get(k)
		})
		is := r.rolled(get)
		if settle(r.key, is, wouldBe, func() []string {
			return slices.DeleteFunc(slices.Clone(r.of), func(o string) bool {
				_, out := vals[statekey.Faulted(o, statekey.FaultAbsent)]
				return out || vals[statekey.Region(o, statekey.HealthRegion)].Text != is
			})
		}) {
			r.least = vals[r.key].Text
		}
	}
}

// causing are the names of the alarms that give owner the health is in the state vals.
func (m *Core) causing(vals map[statekey.Key]Value, owner, is string) []string {
	var out []string
	for k := range vals {
		if k.Class() != statekey.AlarmKey {
			continue
		}
		a, _ := m.head.alarms.named(k.Owner())
		if a.Worsens(statekey.Key(k.Name())) == owner && a.Health.Is == is {
			out = append(out, a.Name)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

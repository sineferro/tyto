// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"cmp"
	"iter"
	"maps"
	"slices"
	"time"

	"github.com/sineferro/roost/platform/statekey"
)

// view is the machine as of one batch; it is never changed once published.
//
// A tick sets signals' quantities, at most all of them, and nothing else, so a view that copied its whole state on
// each commit made a long advance cost ticks times keys. The keys the signal graph fixes, each signal's quantity,
// hold and offset, sit instead in slots, in chunks a view shares with the one before it; the rest sit in a map,
// shared the same way. A commit copies only the chunks it changes, and the map only when it changes a key there.
type view struct {
	seq   uint64
	vals  map[statekey.Key]Value    // every key outside the slots
	stand map[statekey.Key]struct{} // those of them that are held while an alarm stands; never changed in place
	slots []*chunk
	lay   *layout
	cuts  map[string]uint64 // PowerCuts of each computer; never changed in place
	// alarms are those that the state was judged by.
	alarms *alarmTable
	// crosses is that of the batch that left the state
	crosses map[statekey.Key]string
}

const chunkSize = 32

// chunk is chunkSize slots; a gone cell is a slot whose key the view does not hold.
type chunk [chunkSize]cell

// layout is the slots of one machine, fixed once its signal graph is compiled.
type layout struct {
	ix   map[statekey.Key]int
	keys []statekey.Key // by slot
}

func standingIn(vals map[statekey.Key]Value) map[statekey.Key]struct{} {
	out := map[statekey.Key]struct{}{}
	for k := range vals {
		if k.Class() == statekey.AlarmKey {
			out[k] = struct{}{}
		}
	}
	return out
}

// view is vals as the view of seq; it keeps no reference to vals.
func (l *layout) view(seq uint64, vals map[statekey.Key]Value) *view {
	v := &view{seq: seq, vals: make(map[statekey.Key]Value, len(vals)), lay: l}
	for i := 0; i < len(l.keys); i += chunkSize {
		c := new(chunk)
		for j := range c {
			c[j].gone = true
		}
		v.slots = append(v.slots, c)
	}
	for k, val := range vals {
		if i, ok := l.ix[k]; ok {
			v.slots[i/chunkSize][i%chunkSize] = cell{v: val}
		} else {
			v.vals[k] = val
		}
	}
	v.stand = standingIn(v.vals)
	return v
}

func (v *view) Seq() uint64 { return v.seq }

func (v *view) Value(key statekey.Key) (Value, bool) {
	if i, ok := v.lay.ix[key]; ok {
		return v.slot(i)
	}
	val, ok := v.vals[key]
	return val, ok
}

func (v *view) get(key statekey.Key) (Value, bool) { return v.Value(key) }

func (v *view) text(key statekey.Key) string {
	val, _ := v.Value(key)
	return val.Text
}

func (v *view) slot(i int) (Value, bool) {
	c := v.slots[i/chunkSize][i%chunkSize]
	return c.v, !c.gone
}

// all is every key the view holds and its value.
func (v *view) all() iter.Seq2[statekey.Key, Value] {
	return func(yield func(statekey.Key, Value) bool) {
		for k, val := range v.vals {
			if !yield(k, val) {
				return
			}
		}
		for i, k := range v.lay.keys {
			if val, ok := v.slot(i); ok && !yield(k, val) {
				return
			}
		}
	}
}

// next is v with changes made, as the view of seq; at gives each change's slot, or -1 for a key outside them.
func (v *view) next(seq uint64, changes []Change, at []int) *view {
	n := &view{seq: seq, vals: v.vals, stand: v.stand, slots: v.slots, lay: v.lay, cuts: v.cuts, alarms: v.alarms,
		crosses: v.crosses}
	ownSlots, ownVals, ownStand := false, false, false
	for i, c := range changes {
		if s := at[i]; s >= 0 {
			if !ownSlots {
				n.slots, ownSlots = append([]*chunk(nil), v.slots...), true
			}
			if n.slots[s/chunkSize] == v.slots[s/chunkSize] {
				fresh := *v.slots[s/chunkSize]
				n.slots[s/chunkSize] = &fresh
			}
			at := &n.slots[s/chunkSize][s%chunkSize]
			if *at = (cell{gone: true}); !c.Gone {
				*at = cell{v: c.Value}
			}
			continue
		}
		if !ownVals {
			n.vals, ownVals = make(map[statekey.Key]Value, len(v.vals)+1), true
			maps.Copy(n.vals, v.vals)
		}
		if c.Gone {
			delete(n.vals, c.Key)
		} else {
			n.vals[c.Key] = c.Value
		}
		if c.Key.Class() != statekey.AlarmKey {
			continue
		}
		if !ownStand { // readers go over the one of v
			n.stand, ownStand = maps.Clone(v.stand), true
		}
		if c.Gone {
			delete(n.stand, c.Key)
		} else {
			n.stand[c.Key] = struct{}{}
		}
	}
	return n
}

// stamped is a view read at one instant of the clock.
type stamped struct {
	*view
	now time.Time
}

func (s stamped) Now() time.Time { return s.now }

// View is the machine now: the current view, dated by the clock at this read and not by its last batch.
func (m *Core) View() Instant { return stamped{m.pub.cur.Load(), m.clk.Now()} }

// PowerCuts counts how often the computer lost its power, in a cycle or for longer, while the machine ran that v is a view of.
// It tells of a cycle that is over, however many batches were dropped since. It is no part of the machine's state: a snapshot
// has none, and a restore leaves the count as it is.
func PowerCuts(v Instant, computer string) uint64 {
	s, ok := v.(stamped)
	if !ok {
		return 0
	}
	return s.cuts[computer]
}

// State is the machine now, as View is, and every key it holds, in order.
func (m *Core) State() (Instant, []Change) {
	v := m.pub.cur.Load()
	return stamped{v, m.clk.Now()}, v.state()
}

// state is every key that the view holds, in order.
func (v *view) state() []Change {
	var held []Change
	for k, val := range v.all() {
		held = append(held, Change{Key: k, Value: val})
	}
	slices.SortFunc(held, func(a, b Change) int { return cmp.Compare(a.Key, b.Key) })
	return held
}

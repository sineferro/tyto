// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"slices"
	"time"

	"github.com/sineferro/roost/platform/statekey"
)

// txn is one command's working copy: nothing reaches the machine until it commits.
type txn struct {
	scratch
	at   time.Time // the instant the command or transition applies at
	base *view
	over map[statekey.Key]cell // what it sets outside the slots
	// whether it is a tick straight after another, which leaves the validity of every signal as it sets it
	again bool
	sched []pending

	wrote    ConsoleWrite // what a host writes to its console
	unread   []string     // the computers whose hosts lose what was typed to them
	orders   []hostOrder  // what the backends of computers are told, once it commits
	ordered  []string     // the computers whose boot order it writes, other than by their guests' word
	ending   string       // the computer whose power-off request ends in it, while it does
	as       string       // the reset that a power-on in it is to the choices of the parts, "" for a DC cycle
	forced   bool         // whether a power-on in it takes no guard of the computer's
	arrived  *Install     // the image whose install a reset or a power-on in it is to begin, until its versions are held
	asking   []string     // the computers whose start it holds for a BIOS
	answered []string     // the computers whose hold it ends
	cause    Command      // what the batch is caused by in place of the command that made it, when that has one
}

// scratch is what a txn uses that the next can use again, so nothing keeps any of it past the txn.
type scratch struct {
	slots []slotCell // what it sets in the slots, by slot, once it sets any
	order []statekey.Key
	place []int // by place in order, the key's slot, or -1 for one outside them

	changes    []Change // what diff makes, for commit alone
	slotted    []int
	own, valid []Validity // what validities makes
}

type cell struct {
	v    Value
	gone bool
}

type slotCell struct {
	cell
	set bool
}

func (m *Core) begin(at time.Time) *txn {
	tx := &txn{at: at, base: m.head, scratch: m.spare, sched: slices.Clone(m.sched.due)}
	m.spare = scratch{}
	return tx
}

func (t *txn) get(k statekey.Key) (Value, bool) {
	if i, ok := t.base.lay.ix[k]; ok {
		return t.slot(i)
	}
	if c, ok := t.over[k]; ok {
		return c.v, !c.gone
	}
	v, ok := t.base.vals[k]
	return v, ok
}

func (t *txn) slot(i int) (Value, bool) {
	if t.slots != nil && t.slots[i].set {
		return t.slots[i].v, !t.slots[i].gone
	}
	return t.base.slot(i)
}

func (t *txn) text(k statekey.Key) string {
	v, _ := t.get(k)
	return v.Text
}

func (t *txn) set(k statekey.Key, c cell) {
	if i, ok := t.base.lay.ix[k]; ok {
		t.setSlot(i, c)
		return
	}
	if _, ok := t.over[k]; !ok {
		t.order, t.place = append(t.order, k), append(t.place, -1)
	}
	if t.over == nil {
		t.over = map[statekey.Key]cell{}
	}
	t.over[k] = c
}

func (t *txn) setSlot(i int, c cell) {
	if t.slots == nil {
		t.slots = make([]slotCell, len(t.base.lay.keys))
	}
	if !t.slots[i].set {
		t.order, t.place = append(t.order, t.base.lay.keys[i]), append(t.place, i)
	}
	t.slots[i] = slotCell{c, true}
}

func (t *txn) put(k statekey.Key, text string) { t.set(k, cell{v: Value{Text: text, Validity: Valid}}) }

func (t *txn) drop(k statekey.Key) { t.set(k, cell{gone: true}) }

// putOrDrop has k hold text, or nothing where that is empty.
func (t *txn) putOrDrop(k statekey.Key, text string) {
	if text == "" {
		t.drop(k)
	} else {
		t.put(k, text)
	}
}

// clear drops k where it is held: a key dropped is one that the transaction set, whether it was held or not.
func (t *txn) clear(k statekey.Key) {
	if _, ok := t.get(k); ok {
		t.drop(k)
	}
}

// scheduled is where the transition ev of target is in the schedule, -1 where it has none.
func (t *txn) scheduled(target, ev string) int {
	return slices.IndexFunc(t.sched, func(p pending) bool { return p.Target == target && p.Event == ev })
}

// cancel takes the transition ev of target off the schedule.
func (t *txn) cancel(target, ev string) {
	t.sched = slices.DeleteFunc(t.sched, func(p pending) bool { return p.Target == target && p.Event == ev })
}

// keys are the keys of one class that owner holds, sorted.
func (t *txn) keys(class statekey.KeyClass, owner string) []statekey.Key {
	var out []statekey.Key
	of := func(k statekey.Key) bool {
		p := k.Parts()
		return p.Class == class && p.Owner == owner
	}
	// Every caller lists a class before it sets any key of it, but a key the txn has set must still come from what it
	// set, once, and not at all once dropped, or keys would answer differently by where in a command it is called.
	for k := range t.base.all() {
		if of(k) && !slices.Contains(t.order, k) {
			out = append(out, k)
		}
	}
	for _, k := range t.order {
		if _, ok := t.get(k); ok && of(k) {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

// release keeps tx's scratch, its slot cells cleared, for the next txn: tx is done with once committed.
func (m *Core) release(tx *txn) {
	for _, s := range tx.place {
		if s >= 0 {
			tx.slots[s] = slotCell{}
		}
	}
	tx.order, tx.place = tx.order[:0], tx.place[:0]
	m.spare, tx.scratch = tx.scratch, scratch{}
}

// diff appends to changes what tx changes of the view old, in the order it set the keys, once the validity of the signals
// is taken again for what it changed, and to slots the slot of each change, or -1 for a key outside them.
func (m *Core) diff(tx *txn, old *view, changes []Change, slots []int) ([]Change, []int) {
	if !tx.again {
		m.revalidate(tx)
	}
	for i := range tx.order {
		if c, ok := tx.change(i, old); ok {
			changes, slots = append(changes, c), append(slots, tx.place[i])
		}
	}
	return changes, slots
}

// change is what the i-th key tx set changes of old, if anything.
func (t *txn) change(i int, old *view) (Change, bool) {
	k := t.order[i]
	var c cell
	var was Value
	var had bool
	if s := t.place[i]; s >= 0 {
		c = t.slots[s].cell
		was, had = old.slot(s)
	} else {
		c = t.over[k]
		was, had = old.vals[k]
	}
	if c.gone {
		return Change{Key: k, Gone: true}, had
	}
	return Change{Key: k, Value: c.v}, !had || was != c.v
}

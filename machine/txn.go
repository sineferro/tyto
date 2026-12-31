// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"maps"
	"slices"
	"time"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine/signal"
)

// txn is one command's working copy, or that of several done together: nothing reaches the machine until it is finished.
type txn struct {
	scratch
	at   time.Time // the instant the command or transition applies at
	base *view     // the machine as the last command that it did left it
	done []deed
	over map[statekey.Key]cell // what it sets outside the slots
	// whether it is a tick straight after another, which leaves the validity of every signal as it sets it
	again   bool
	sched   []pending
	alarms  *alarmTable
	rearmed bool // whether it judges an alarm that is another than it was
	// the external feeds lost while another gives AC, sorted; never changed in place
	lostFeeds []string
	first     *baseline

	wrote    []ConsoleWrite // what a host writes to its console
	cut      []string       // the computers whose power went, one for each time
	lost     []string       // the parts that went without power in it, which may have it again
	unread   []string       // the computers whose hosts lose what was typed to them
	orders   []hostOrder    // what the backends of computers are told, once it commits
	ordered  []string       // the computers whose boot order it writes, other than by their guests' word
	ending   string         // the computer whose power-off request ends in it, while it does
	as       string         // the reset that a power-on in it is to the choices of the parts, "" for a DC cycle
	forced   bool           // whether a power-on in it takes no guard of the computer's
	arrived  *Install       // the image whose install a reset or a power-on in it is to begin, until its versions are held
	asking   []string       // the computers whose start it holds for a BIOS
	answered []string       // the computers whose hold it ends
	cause    Command        // what the batch is caused by in place of the command that made it, when that has one
	renewed  []string       // the parts that came from outside: new ones, and those that were out
	// the parts whose health an alarm may worsen, whose kept health is to be the health that they have once the command is
	// done: what worsens that and is to end with the command has to end in it
	unkept []string
	// by part, the worst health that alarms gave which it takes back: what a part keeps goes back with it, but for a worse one,
	// which came of something else
	withdrawn map[string]string
	crosses   map[statekey.Key]string // the view's that it leaves
	told      []signal.Told           // what tellAgain has it tell the signals, nil for what the metal last told them
}

// scratch is what a txn uses that the next can use again, so nothing keeps any of it past the txn.
type scratch struct {
	slots []slotCell // what it sets in the slots, by slot, once it sets any
	order []statekey.Key
	place []int // by place in order, the key's slot, or -1 for one outside them

	changes    []Change // what diff makes of a commit
	slotted    []int
	own, valid []Validity // what validities makes
}

// deed is one command that a txn did: what it changed, every key it set, and the machine as it left it.
type deed struct {
	cause   Command
	changes []Change
	targets []statekey.Key
	left    *view
	crossed bool // whether it changed which limits are passed
}

type cell struct {
	v    Value
	gone bool
	anew bool // whether it is told of though the key held the same: what it was went before
}

type slotCell struct {
	cell
	set bool
}

func (m *Core) begin(at time.Time) *txn {
	tx := &txn{at: at, base: m.head, scratch: m.spare, sched: slices.Clone(m.sched.due), alarms: m.head.alarms,
		lostFeeds: m.lostFeeds, first: m.first}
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
	switch {
	case t.slots == nil || !t.slots[i].set:
		return t.base.slot(i)
	case t.slots[i].gone: // that of a limit has the text that its change tells
		return Value{}, false
	}
	return t.slots[i].v, true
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

// writeTo gives vals what t sets.
func (t *txn) writeTo(vals map[statekey.Key]Value) {
	for _, k := range t.order {
		if v, ok := t.get(k); ok {
			vals[k] = v
		} else {
			delete(vals, k)
		}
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

// did has all that tx set since the last command it did be of cause, or of the cause that tx has in its place. What that
// changed may change which signals are valid, so their validity is taken again with it.
func (m *Core) did(tx *txn, cause Command) {
	if tx.cause.Act != nil {
		cause = tx.cause
	}
	changes, slots, crossed := m.diff(tx, tx.changes, tx.slotted)
	tx.changes, tx.slotted = nil, slots[:0]
	d := deed{cause: cause, changes: changes, targets: tx.order, left: tx.base, crossed: crossed}
	if len(changes) > 0 {
		d.left = tx.base.next(tx.base.seq+uint64(len(changes)), changes, slots)
		d.left.alarms, d.left.crosses = tx.alarms, tx.crosses
		if len(tx.cut) > 0 {
			d.left.cuts = maps.Clone(d.left.cuts)
			if d.left.cuts == nil {
				d.left.cuts = map[string]uint64{}
			}
			for _, id := range tx.cut {
				d.left.cuts[id]++
			}
		}
	}
	tx.cut = nil
	tx.done = append(tx.done, d)
}

// goOn has tx do another command, on the machine as the last one left it.
func (t *txn) goOn() {
	t.unset()
	t.base, t.order, t.place, t.over = t.done[len(t.done)-1].left, nil, nil, nil
	t.cause, t.forced, t.unkept, t.withdrawn = Command{}, false, nil, nil
}

// unset clears the slot cells that t set.
func (t *txn) unset() {
	for _, s := range t.place {
		if s >= 0 {
			t.slots[s] = slotCell{}
		}
	}
}

// release keeps tx's scratch, its slot cells cleared, for the next txn: tx is done with once committed.
func (m *Core) release(tx *txn) {
	tx.unset()
	tx.order, tx.place = tx.order[:0], tx.place[:0]
	m.spare, tx.scratch = tx.scratch, scratch{}
}

// diff appends to changes what tx changes of its base, in the order it set the keys, once the validity of the signals
// is taken again for what it changed and with it the limits they are past and the healths, and to slots the slot of each change,
// or -1 for a key outside them. It says whether any limit is passed that was not, or the other way round.
func (m *Core) diff(tx *txn, changes []Change, slots []int) ([]Change, []int, bool) {
	if !tx.again && m.revalidate(tx) {
		if m.metal != nil {
			m.tellAgain(tx)
		}
		// A sensor has a value as soon as its part has power: a guard on it, and whoever reads next, need not wait for a tick.
		m.open(tx, tx.at, func(v Value) bool { return v.Validity == Valid })
	}
	if m.metal != nil {
		m.tellEdge(tx, m.toldIn(tx))
	}
	crossed := m.judge(tx, false)
	m.judgeAlarms(tx, false)
	if tx.rates() {
		m.updateHealth(tx)
		m.judgeAlarms(tx, true)
	}
	for i := range tx.order {
		if c, ok := tx.change(i, tx.base); ok {
			changes, slots = append(changes, c), append(slots, tx.place[i])
		}
	}
	return changes, slots, crossed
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
		gone := Change{Key: k, Gone: true}
		if class := k.Class(); class == statekey.LimitKey || class == statekey.AlarmKey {
			gone.Value = c.v
		}
		return gone, had
	}
	return Change{Key: k, Value: c.v}, !had || was != c.v || c.anew || t.crosses[k] != old.crosses[k]
}

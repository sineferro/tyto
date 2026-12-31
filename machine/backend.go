// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"encoding/json"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine/backend"
)

// maxOrders bounds the orders that wait for one computer's backend.
var maxOrders = 1 << 10

// staleStart is the constraint of a guest's word about a start that does not run, or a boot of it that a reset has ended.
const staleStart = "stale-start"

// restartFor is how long after its press a graceful restart waits for the guest to turn off before the ask lapses.
const restartFor = 5 * time.Minute

// hostOrder is an order for the backend of a computer, its start numbered once the transaction that holds it commits. It
// may instead be a note to the attachment, with no Op of a backend's, which no backend gets.
type hostOrder struct {
	computer string
	backend.Order
	at      time.Time // the transaction's instant
	restart bool      // of a press: it asks a restart, not a shutdown
	ends    bool      // of a kill: it ends a power-off request
}

// The notes a transaction holds for an attachment, in place of an order.
const (
	noteForget      backend.Op = "forget" // the boot ended: a restart asked for, and a handover kept, are forgotten
	noteDropRestart backend.Op = "unask"  // a press asked the OS to go down: only a restart asked for is forgotten
	noteReboot      backend.Op = "reboot" // the guest reset itself: a reset of the machine's where its boot is owed something
	noteSpent       backend.Op = "spent"  // the boot takes no request any more: it took its own, or could not be given it
	noteMissed      backend.Op = "missed" // the boot could not be given the order written last
	noteLeave       backend.Op = "leave"  // the guest turned itself off
)

// attachment is what the writer keeps of a computer's backend: which start the computer is at, the orders waiting
// to reach the backend, and the restart asked for. It is no state of the machine.
type attachment struct {
	last      uint64 // the number of the last start
	resets    uint64 // how many resets have been ordered of it, 0 while it does not run
	running   bool   // whether that start still runs
	asked     uint64 // the asking of a device within that the next reset serves, 0 for none
	queue     *orderQueue
	mains     bool      // the backend is told of the machine's AC
	bare      bool      // the backend has no firmware, so the timers walk the POST to its end
	restartBy time.Time // when a restart asked of the OS lapses; zero when none
	leaving   bool      // the guest turned itself off in time to restart, and its power-off has not ended
	handover  string    // the one the guest's firmware made while its POST was hung, keptFound or keptNothing; "" for none

	attached backend.Attached     // what the backend was last told of what is attached to its computer
	parts    map[string]*presence // the parts that it names; nil for a backend that names none

	boot    backend.Boot // what the last start or reset was given
	request string       // the boot request it was given and has yet to take, as the region has it, "" for none
	ignored bool         // whether that request is one the boot ignores
	written uint64       // how many orders its boots were given since the backend was attached
	missed  bool         // the boot could not be given the last of them
}

// presence is whether a part works, and how many times it has stopped.
type presence struct {
	works bool
	gone  uint64
}

// forget drops what the end of a start, or a reset of it, leaves of no use: a restart asked for, and a handover kept for the
// boot that is over.
func (a *attachment) forget() { a.restartBy, a.leaving, a.handover = time.Time{}, false, "" }

// press asks the OS by an order at once, or at the end of its delay once it is up to delay it. An OS that ignores it is
// asked nothing, whatever state it is in, and nor is one that has not begun, where the backend has no firmware to ask.
func (m *Core) press(tx *txn, at time.Time, a Power) {
	c := a.Computer
	resp, delay := respond(m.hosts[c], tx.text(statekey.Region(c, statekey.OSResponse)))
	noOS := m.firmware(c) == nil && m.booting(tx, c)
	if tx.text(statekey.Region(c, statekey.PowerRegion)) != statekey.PowerOn || resp == OSIgnores || tx.requested(c) || noOS {
		return
	}
	if a.Op != Restart {
		tx.give(c, noteDropRestart)
	}
	if resp == OSDelays && !m.booting(tx, c) {
		ev := evShutdown
		if a.Op == Restart {
			ev = evRestart
		}
		tx.sched = append(tx.sched, pending{Due: at.Add(delay), Target: c, Event: ev})
		return
	}
	tx.pressed(c, a.Op == Restart)
}

// firmware is what the writer keeps of a computer's backend whose firmware ends the POST; nil for a computer with no backend
// and for one whose backend has none.
func (m *Core) firmware(computer string) *attachment {
	if a := m.computers[computer].att; a != nil && !a.bare {
		return a
	}
	return nil
}

// handover has the software of a computer whose backend has no firmware begin, as its boot is complete.
func (m *Core) handover(tx *txn, computer string) {
	if a := m.computers[computer].att; a != nil && a.bare {
		tx.give(computer, backend.Handover)
	}
}

// told has the backend of a computer, if it has one, given op once what tx does is committed.
func (m *Core) told(tx *txn, computer string, op backend.Op) {
	if m.computers[computer].att != nil {
		tx.give(computer, op)
	}
}

// mains has the backends that follow the machine's AC told that it went or came back.
func (m *Core) mains(tx *txn, op backend.Op) {
	for id, c := range m.computers {
		if c.att != nil && c.att.mains {
			tx.give(id, op)
		}
	}
}

func (tx *txn) give(computer string, op backend.Op) {
	tx.orders = append(tx.orders, hostOrder{computer: computer, Order: backend.Order{Op: op}, at: tx.at,
		ends: op == backend.Kill && tx.ending == computer})
}

func (tx *txn) pressed(computer string, restart bool) {
	tx.give(computer, backend.Press)
	tx.orders[len(tx.orders)-1].restart = restart
}

// Backend runs a computer's host, as Attach takes it: the host port, which only the machine's own packages know by its parts.
type Backend = backend.Backend

// Attach has b run computer's host from now on, in place of the timers, and gives it a start at once if the computer is
// powered. The computer must be one of the machine's hosts and have no backend yet, or Attach is ErrConfig.
func (m *Core) Attach(computer string, b Backend) error {
	err := ErrConfig
	if !m.submit(func() {
		m.drain(m.now())
		_, hosted := m.hosts[computer]
		if b == nil || !hosted || m.computers[computer].att != nil {
			return
		}
		_, bare := b.(backend.Software)
		a := &attachment{queue: &orderQueue{b: b}, bare: bare}
		if p, ok := b.(backend.Mains); ok {
			a.mains = p.FollowsAC()
		}
		if p, ok := b.(backend.Parts); ok && len(p.Parts()) > 0 {
			a.parts = map[string]*presence{}
			for _, part := range p.Parts() {
				a.parts[part] = &presence{}
			}
		}
		m.computers[computer].att = a
		m.computers[computer].ordered = m.head.text(statekey.Region(computer, statekey.BootEntries)) != ""
		m.align()
		err = nil
	}) {
		return ErrStopped
	}
	return err
}

// TakeBackends has m go on with the backends of from, a machine it replaces, and ends m's rest: SaveAtRest left from at
// rest, and InstallAtRest m with what it saved. The order queues move with what waits in them, each computer's last start
// and whether it runs, a restart asked for, and whether a boot order waits for its next boot. So do the BIOS and the numbers
// of their holds: a hold that goes on in m takes the answer to it, and no answer of before takes a later one. from has none
// afterwards and gives no more orders; a backend of a computer m has no host for is killed, and any other is given a start or a
// kill where its computer's power and its start disagree. Where m has stopped, it takes nothing: from keeps its backends,
// and stays at rest until it is resumed.
//
// It runs on m's writer and, within that, on from's, which never waits for m. A transition goes
// on in m, from its install, with what was left of it at the save; what falls due on m before it has the backends is applied
// once it has them. So each transition is ordered once. A boot order written to from after its save is lost with from, and m
// gives the next boot the one it has from the save, as if that was written again.
func (m *Core) TakeBackends(from *Core) {
	m.submit(func() {
		left := map[string]computer{}
		detach := func() {
			for id, c := range from.computers {
				left[id] = *c
				c.att, c.bios, c.ordered = nil, nil, false
			}
		}
		if !from.submit(detach) {
			<-from.w.done
			detach()
		}
		for id, was := range left {
			if _, hosted := m.hosts[id]; !hosted {
				if a := was.att; a != nil {
					a.queue.give(backend.Order{Op: backend.Kill, Start: a.last, Resets: a.resets})
				}
				continue
			}
			c := m.computers[id]
			c.asks = max(c.asks, was.asks)
			if slices.ContainsFunc(m.sched.due, func(p pending) bool { return p.Target == id && p.Event == evAsk }) {
				c.open = was.open
			}
			if was.bios != nil {
				c.bios = was.bios
			}
			if was.att != nil {
				c.att, c.ordered = was.att, c.ordered || was.ordered
			}
		}
		m.align()
		m.sched.still = time.Time{}
		m.catchUp()
	})
}

// hostPowered says whether a computer's host runs by what the machine holds: its power is on, or going off, and it is not halted.
func (m *Core) hostPowered(computer string) bool {
	power := m.head.text(statekey.Region(computer, statekey.PowerRegion))
	_, halted := m.head.Value(statekey.Region(computer, statekey.Halted))
	return !halted && (power == statekey.PowerOn || power == statekey.PoweringOff)
}

// align gives each backend a start where its computer is powered and no start runs, and a kill where it is not and one does.
func (m *Core) align() {
	for _, c := range slices.Sorted(maps.Keys(m.computers)) {
		switch a := m.computers[c].att; {
		case a == nil:
		case m.hostPowered(c) && !a.running:
			a.last++
			a.running = true
			m.given = append(m.given, hostOrder{computer: c, Order: backend.Order{Op: backend.Start, Start: a.last,
				Boot: m.carry(c, a), Attached: m.tell(c, a)}})
			if h := m.hosts[c]; a.bare && (len(h.Post) == 0 ||
				m.head.text(statekey.Region(c, statekey.BootProgress)) == h.Complete) {
				o := backend.Order{Op: backend.Handover, Start: a.last}
				m.given = append(m.given, hostOrder{computer: c, Order: o})
			}
			if hung := m.head.text(statekey.Faulted(c, statekey.FaultPostHang)); hung != "" &&
				hung == m.head.text(statekey.Region(c, statekey.BootProgress)) {
				o := backend.Order{Op: backend.Pause, Start: a.last}
				m.given = append(m.given, hostOrder{computer: c, Order: o})
			}
		case !m.hostPowered(c) && a.running:
			m.given = append(m.given, hostOrder{computer: c, Order: backend.Order{Op: backend.Kill, Start: a.last,
				Resets: a.resets}})
			a.running, a.resets, a.asked = false, 0, 0
			a.forget()
		case a.running:
			m.reconcile(c, a)
		}
	}
}

// works says whether a part does what it is there for in a computer: it is sound, has power, and is reached by that one.
func (m *Core) works(get func(statekey.Key) (Value, bool), computer, part string) bool {
	in, fed := m.sound(get, part)
	_, reached := m.reached(get, computer, part, nil)
	return in && fed && reached
}

// sound says of a part, whatever is above it on a bus, whether it is in, not dark, and with its link up where it has one, and
// whether it has power. Its power is that of the nearest part up from it that has one of its own; where none has, it is the
// computer's, which is there for as long as its host runs.
func (m *Core) sound(get func(statekey.Key) (Value, bool), part string) (in, fed bool) {
	_, known := m.hw.Components[part]
	_, dark := get(statekey.Faulted(part, statekey.FaultDark))
	if _, linked := m.pl.links[part]; !known || dark || linked && m.trained(get, part) == 0 {
		return false, false
	}
	fed = true
	own := false
	for p := part; p != ""; p = m.hw.Components[p].Board {
		if _, out := get(statekey.Faulted(p, statekey.FaultAbsent)); out {
			return false, false
		}
		if power, has := get(statekey.Region(p, statekey.PowerRegion)); has && !own {
			fed, own = power.Text == statekey.PowerOn, true
		}
	}
	return true, fed
}

// attend takes how the parts that a, the backend of c, names are now, those of lost and those behind them having gone
// meanwhile, back or not, and says whether that is another than it was.
func (m *Core) attend(c string, a *attachment, lost []string) bool {
	changed := false
	for part, p := range a.parts {
		works := m.works(m.head.Value, c, part)
		_, stayed := m.reached(m.head.Value, c, part, lost)
		if p.works && (!works || !stayed || slices.Contains(lost, part)) {
			p.gone++
			changed = true
		}
		changed = changed || works != p.works
		p.works = works
	}
	return changed
}

// attachedOf is what is attached to a computer, as the machine holds it now.
func (m *Core) attachedOf(computer string, a *attachment) backend.Attached {
	images, ports := map[string]string{}, []string{}
	served := !slices.ContainsFunc(slices.Collect(maps.Keys(m.pl.bodies)), func(ctl string) bool {
		return m.hw.Wiring[ctl].Power == computer && m.out(m.head.Value, ctl)
	})
	for k, v := range m.head.all() {
		p := k.Parts()
		if p.Owner != computer || p.Class == statekey.MediaKey && !served {
			continue
		}
		switch p.Class {
		case statekey.MediaKey:
			images[p.Name] = v.Text
		case statekey.CableKey, statekey.LinkDownKey: // a port that PortUp has as not up
			ports = append(ports, p.Name)
		}
	}
	slices.Sort(ports)
	ports = slices.Compact(ports)
	var out backend.Attached
	if len(images) > 0 {
		b, _ := json.Marshal(images)
		out.Media = string(b)
	}
	if len(ports) > 0 {
		b, _ := json.Marshal(ports)
		out.Cables = string(b)
	}
	if a.parts != nil {
		m.attend(computer, a, nil)
		working := map[string]uint64{}
		for part, p := range a.parts {
			if p.works {
				working[part] = p.gone
			}
		}
		b, _ := json.Marshal(working)
		out.Parts = string(b)
	}
	return out
}

// tell is what a start or reset of a computer's backend is told of what is attached, which the attachment then holds as told.
func (m *Core) tell(c string, a *attachment) backend.Attached {
	a.attached = m.attachedOf(c, a)
	return a.attached
}

// reconcile tells the backend of a computer that runs what is attached to it, where that is not what it was last told.
func (m *Core) reconcile(c string, a *attachment) {
	now := m.attachedOf(c, a)
	for _, o := range []struct {
		op      backend.Op
		changed bool
	}{{backend.Media, now.Media != a.attached.Media}, {backend.Cable, now.Cables != a.attached.Cables},
		{backend.Part, now.Parts != a.attached.Parts}} {
		if o.changed {
			order := backend.Order{Op: o.op, Start: a.last, Resets: a.resets, Attached: now}
			m.given = append(m.given, hostOrder{computer: c, Order: order})
		}
	}
	a.attached = now
}

// bootOf is what a boot of a computer is given, as the machine holds it now, and the request it is given as the region has it.
// A boot order written since the last boot counts as one more, whatever its text: the guest may have left it unheard.
func (m *Core) bootOf(c string, a *attachment) (b backend.Boot, request string, ignored bool) {
	armed := func(name string) bool { _, ok := m.head.Value(statekey.Faulted(c, name)); return ok }
	b = backend.Boot{Entries: m.head.text(statekey.Region(c, statekey.BootEntries)), Written: a.written,
		Nothing: m.bootless(m.head.Value, c)}
	if m.computers[c].ordered {
		b.Written++
	}
	enabled := m.head.text(statekey.Region(c, statekey.BootEnabled))
	if target := m.head.text(statekey.Region(c, statekey.BootTarget)); target != "" && (enabled == statekey.Once ||
		enabled == statekey.Continuous) {
		next := m.head.text(statekey.Region(c, statekey.BootNext))
		request = requestText(target, next, enabled)
		ignored = armed(statekey.FaultIgnoreOverride)
		if !ignored {
			b.Target, b.Next = target, next
		}
	}
	return b, request, ignored
}

// carry is what a start or reset of a computer's backend gives its boot, which the attachment then holds as given.
func (m *Core) carry(c string, a *attachment) backend.Boot {
	b, request, ignored := m.bootOf(c, a)
	a.written, a.missed, m.computers[c].ordered = b.Written, false, false
	a.boot, a.request, a.ignored = b, request, ignored
	return b
}

// owed says whether the boot that a guest's own reset begins is to be given something: a request stands, an order was written
// or is one that the last boot could not be given, or the boot finds what it did not.
func (m *Core) owed(c string, a *attachment) bool {
	b, request, _ := m.bootOf(c, a)
	return request != "" || b.Written != a.written || a.missed || b.Nothing != a.boot.Nothing
}

// restart is the power-on that ends a restart asked of a computer's OS, as it would be asked for by the scheduler: it
// takes the guards, constraints and delay of any power-on, and leaves the computer off where one refuses it. To the choices of
// its parts it is the host reset that it is where no guest goes off for it.
func (m *Core) restart(computer string, at, now time.Time) {
	tx := m.begin(at)
	tx.as = string(HostReset)
	if r := m.power(tx, at, Power{Computer: computer, Op: On}, false); r.Outcome != "" {
		return
	}
	m.relink(tx)
	m.commit(tx, Command{From: Source{Kind: Scheduler}, Act: Power{Computer: computer, Op: On}}, at, now)
}

// number takes the orders tx holds, as the starts they are of, for dispatch to give: a start while one runs, and any other
// order while none runs, is none. It also takes what tx notes of a restart asked for.
func (m *Core) number(tx *txn) {
	for _, c := range tx.ordered {
		m.computers[c].ordered = true
	}
	for _, c := range slices.Sorted(maps.Keys(m.computers)) {
		if a := m.computers[c].att; a != nil && m.attend(c, a, tx.lost) {
			m.told(tx, c, backend.Part) // last, so that a kill of the same act has nothing taken out before it
		}
	}
	for _, o := range tx.orders {
		a := m.computers[o.computer].att
		if o.Op == noteReboot {
			o.Op = noteForget
			// One that the boot has not taken may stand in the backend still, withdrawn or not.
			untaken := a.request != ""
			if a.request = ""; untaken || m.owed(o.computer, a) {
				o.Op = backend.Reset
			}
		}
		switch o.Op {
		case noteForget:
			a.forget()
			continue
		case noteDropRestart:
			// The boot goes on until the OS goes down, so what it held stays.
			a.restartBy, a.leaving = time.Time{}, false
			continue
		case noteLeave:
			a.leaving = !a.restartBy.IsZero() && !o.at.After(a.restartBy)
			if !a.leaving {
				a.forget()
			}
			continue
		case noteSpent:
			a.request = ""
			continue
		case noteMissed:
			a.missed = true
			continue
		case noteKeep:
			a.handover = o.Data
			continue
		case noteDrop:
			a.handover = ""
			continue
		case backend.Reset:
			a.forget()
		case backend.Kill:
			if o.ends && a.leaving {
				m.again = append(m.again, o.computer)
			}
			a.forget()
		}
		if o.Op != backend.Dark && o.Op != backend.Lit && (o.Op == backend.Start) == a.running {
			continue
		}
		switch o.Op {
		case backend.Start:
			a.last++
			a.running, a.resets = true, 0
		case backend.Reset:
			a.resets++
			o.Asked, a.asked = a.asked, 0
		case backend.Kill:
			a.running = false
		case backend.Press:
			if o.restart {
				a.restartBy = o.at.Add(restartFor)
			}
		}
		o.Start, o.Resets = a.last, a.resets
		if !a.running {
			a.resets, a.asked = 0, 0
		}
		switch o.Op {
		case backend.Start, backend.Reset:
			o.Boot, o.Attached = m.carry(o.computer, a), m.tell(o.computer, a)
		case backend.Media, backend.Cable, backend.Part:
			// A change undone before its order is given leaves the backend with what it was told.
			was := a.attached
			if o.Attached = m.tell(o.computer, a); o.Attached == was {
				continue
			}
		}
		m.given = append(m.given, o)
	}
}

// dispatch gives the backends the orders of this step.
func (m *Core) dispatch() {
	m.tellBIOS()
	for _, o := range m.given {
		m.computers[o.computer].att.queue.give(o.Order)
	}
	m.given = m.given[:0]
}

// orderQueue is the orders waiting for one backend, and the one goroutine that gives them to it while any wait.
type orderQueue struct {
	b       backend.Backend
	mu      sync.Mutex
	waiting []backend.Order
	giving  bool
}

// give queues o for the backend, by the bounds that package backend states, and never waits for it. No reset is dropped: a
// machine that counts one its backend never hears of would take no word of the guest again. A start always goes in, as it
// follows a kill. A typing that follows one goes with it, so that one-byte typings fill no slot. A kill ends the start in front
// of it, where the backend can.
func (q *orderQueue) give(o backend.Order) {
	q.queue(o)
	if d, ok := q.b.(backend.Doomer); ok && o.Op == backend.Kill {
		d.Doom(o.Start)
	}
}

func (q *orderQueue) queue(o backend.Order) {
	q.mu.Lock()
	defer q.mu.Unlock()
	switch o.Op {
	case backend.Kill, backend.Reset:
		full := len(q.waiting) >= maxOrders
		q.waiting = slices.DeleteFunc(q.waiting, func(w backend.Order) bool {
			ac := w.Op == backend.Dark || w.Op == backend.Lit
			return w.Op == backend.Type || full && !ac && (o.Op == backend.Kill || w.Op != backend.Start && w.Op != backend.Kill)
		})
	case backend.Dark:
		q.waiting = slices.DeleteFunc(q.waiting, func(w backend.Order) bool {
			return w.Op == backend.Dark || w.Op == backend.Lit
		})
	case backend.Pause, backend.Resume:
		if len(q.waiting) >= maxOrders {
			q.waiting = slices.DeleteFunc(q.waiting, func(w backend.Order) bool {
				return w.Op == backend.Pause || w.Op == backend.Resume
			})
		}
	case backend.Media, backend.Cable, backend.Part:
		q.supersede(o.Op)
	case backend.Type:
		if n := len(q.waiting); n > 0 && q.waiting[n-1].Op == backend.Type && q.waiting[n-1].Start == o.Start {
			q.waiting[n-1].Data += o.Data
			return
		}
	}
	switch o.Op {
	case backend.Press, backend.NMI, backend.Type:
		if len(q.waiting) >= maxOrders {
			return
		}
	}
	q.waiting = append(q.waiting, o)
	if !q.giving {
		q.giving = true
		go q.run()
	}
}

// supersede drops the order of op that waits for the order of it that is given now, which carries all that it did: the one that
// waits after the last start, kill and reset, and, at the bound, every one that waits.
func (q *orderQueue) supersede(op backend.Op) {
	from := 0
	if len(q.waiting) < maxOrders {
		for i := len(q.waiting); i > 0 && from == 0; i-- {
			switch q.waiting[i-1].Op {
			case backend.Start, backend.Kill, backend.Reset:
				from = i
			}
		}
	}
	kept := slices.DeleteFunc(q.waiting[from:], func(w backend.Order) bool { return w.Op == op })
	q.waiting = q.waiting[:from+len(kept)]
}

// typing is how many bytes of typing wait for the backend.
func (q *orderQueue) typing() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	n := 0
	for _, o := range q.waiting {
		if o.Op == backend.Type {
			n += len(o.Data)
		}
	}
	return n
}

func (q *orderQueue) run() {
	for {
		q.mu.Lock()
		if len(q.waiting) == 0 {
			q.giving = false
			q.mu.Unlock()
			return
		}
		o := q.waiting[0]
		q.waiting = q.waiting[1:]
		q.mu.Unlock()
		q.b.Do(o)
	}
}

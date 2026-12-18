// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The transitions of a computer's host backend: a POST step, and its OS acting on a graceful request.
const (
	evProgress = "boot-progress"
	evShutdown = "shutdown"
	evRestart  = "restart"
)

// evApplyDone is the transition that ends a part's firmware apply.
const evApplyDone = "apply-done"

// quiet drops what a computer's host backend has in hand: power going away ends POST and the OS with it. No
// power transition of the computer is pending when it is called. A flash is the part's, not its host's: a reset that
// does not take the part's power leaves it running.
func (tx *txn) quiet(computer string) {
	tx.sched = slices.DeleteFunc(tx.sched, func(p pending) bool { return p.Target == computer && p.Event != evApplyDone })
}

// post starts a computer's POST at at: the settings staged for it apply, unless a fault leaves them unconsumed, and
// its boot progress takes the first state.
func (m *Core) post(tx *txn, at time.Time, computer string) {
	if len(m.hosts[computer].Post) == 0 {
		return
	}
	_, unconsumed := tx.get(Faulted(computer, FaultUnconsumed))
	if staged := tx.keys(StagedKey, computer); !unconsumed && len(staged) > 0 {
		if armed, failing := tx.get(Faulted(computer, FaultApplyFails)); failing {
			tx.drop(Faulted(computer, FaultApplyFails))
			tx.put(Region(computer, ApplyFailed), armed.Text)
			for _, k := range staged {
				if m.hosts[computer].FailureEmpties {
					tx.drop(k)
				}
			}
		} else {
			for _, k := range staged {
				v, _ := tx.get(k)
				apply(tx, computer, k.Name(), v.Text)
				tx.drop(k)
			}
			if _, failed := tx.get(Region(computer, ApplyFailed)); failed {
				tx.drop(Region(computer, ApplyFailed))
			}
		}
	}
	m.enter(tx, at, computer, 0)
}

// messageID is the form of a message's id.
var messageID = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._]{0,127}$`)

// apply sets one of a computer's settings as its firmware reads it: the boot order and mode in the mailbox, any
// other among its settings.
func apply(tx *txn, computer, name, v string) {
	switch name {
	case BootEntries, BootMode:
		tx.put(Region(computer, name), v)
	default:
		tx.put(Setting(computer, name), v)
	}
}

// enter moves a computer's boot progress to the i-th state of its POST at at, and on through any held for no
// time. At the last, boot complete, the computer consumes a one-time boot request; before it, the next step is
// scheduled. A POST that finds nothing to boot ends at the no-boot state in place of boot complete.
func (m *Core) enter(tx *txn, at time.Time, computer string, i int) {
	post := m.hosts[computer].Post
	for ; ; i++ {
		if _, none := tx.get(Faulted(computer, FaultNoBoot)); none && i == len(post)-1 {
			progress(tx, computer, m.hosts[computer].NoBoot, at)
			return
		}
		progress(tx, computer, post[i].State, at)
		if post[i].State == m.hosts[computer].Complete {
			m.consume(tx, computer)
			return
		}
		if tx.text(Faulted(computer, FaultPostHang)) == post[i].State {
			return
		}
		if post[i].For > 0 {
			tx.sched = append(tx.sched, pending{Due: at.Add(post[i].For), Target: computer, Event: evProgress})
			return
		}
	}
}

// consume is boot complete taking a computer's boot request: it records the target, and the entry a next-boot
// target names, and a one-time request is gone. A host that ignores the request records it ignored, which spends the
// fault.
func (m *Core) consume(tx *txn, computer string) {
	target := tx.text(Region(computer, BootTarget))
	if target == "" || tx.text(Region(computer, BootEnabled)) == Disabled {
		return
	}
	tx.put(Region(computer, BootConsumed), target)
	if _, ignore := tx.get(Faulted(computer, FaultIgnoreOverride)); ignore {
		tx.put(Region(computer, BootIgnored), target)
		tx.drop(Faulted(computer, FaultIgnoreOverride))
	} else if _, held := tx.get(Region(computer, BootIgnored)); held {
		tx.drop(Region(computer, BootIgnored))
	}
	if next := tx.text(Region(computer, BootNext)); next != "" {
		tx.put(Region(computer, BootConsumedNext), next)
	} else {
		tx.drop(Region(computer, BootConsumedNext))
	}
	if tx.text(Region(computer, BootEnabled)) == Once {
		for _, item := range []string{BootTarget, BootNext, BootEnabled} {
			tx.drop(Region(computer, item))
		}
	}
}

// hang sets or clears a computer's POST hang at now. A POST standing at the hung state stops there; one standing
// at a state the hang no longer holds goes on, its state held for its time again.
func (m *Core) hang(tx *txn, now time.Time, a Fault) {
	key := Faulted(a.Target, FaultPostHang)
	if a.Clear {
		tx.drop(key)
	} else {
		tx.put(key, a.Arg)
	}
	h := m.hosts[a.Target]
	at := tx.text(Region(a.Target, BootProgress))
	i := slices.IndexFunc(h.Post, func(s Step) bool { return s.State == at })
	if i < 0 || at == h.Complete || tx.text(Region(a.Target, PowerRegion)) != PowerOn || tx.busy(a.Target) {
		return
	}
	stepping := slices.ContainsFunc(tx.sched, func(p pending) bool { return p.Target == a.Target && p.Event == evProgress })
	switch held := tx.text(key) == at; {
	case held && stepping:
		tx.sched = slices.DeleteFunc(tx.sched, func(p pending) bool {
			return p.Target == a.Target && p.Event == evProgress
		})
	case !held && !stepping:
		tx.sched = append(tx.sched, pending{Due: now.Add(h.Post[i].For), Target: a.Target, Event: evProgress})
	}
}

// reorder writes the boot entry order a computer's firmware reads; no entries clear it.
func (m *Core) reorder(tx *txn, a BootOrder) {
	if len(a.Entries) == 0 {
		tx.drop(Region(a.Computer, BootEntries))
		return
	}
	tx.put(Region(a.Computer, BootEntries), entries(a.Entries))
}

// stagedText says whether v is a value a setting named name can stage: a boot order a list of entries, none empty,
// and a boot mode not empty.
func stagedText(name, v string) bool {
	switch name {
	case BootEntries:
		var es []string
		return json.Unmarshal([]byte(v), &es) == nil && len(es) > 0 && !slices.Contains(es, "")
	case BootMode:
		return v != ""
	}
	return true
}

func entries(es []string) string {
	b, _ := json.Marshal(es)
	return string(b)
}

// attach attaches an image to a virtual media slot of a computer, or with none detaches it, unless the computer
// would then hold more attachments than it can.
func (m *Core) attach(tx *txn, a Media) bool {
	key := Attached(a.Computer, a.Slot)
	if a.Image == "" {
		tx.drop(key)
		return true
	}
	if _, held := tx.get(key); !held && len(tx.keys(MediaKey, a.Computer)) >= maxMedia {
		return false
	}
	tx.put(key, a.Image)
	return true
}

// step takes a computer's POST from its present state to the next at at, and says which state it reached.
func (m *Core) step(tx *txn, at time.Time, computer string) string {
	key := Region(computer, BootProgress)
	now := tx.text(key)
	m.enter(tx, at, computer, slices.IndexFunc(m.hosts[computer].Post, func(s Step) bool { return s.State == now })+1)
	return tx.text(key)
}

// ask hands a graceful request to a computer's OS, which acts on it at its time unless it ignores it. A computer
// that is not on, not yet booted, or whose OS already has a request in hand, takes it to no effect.
func (m *Core) ask(tx *txn, now time.Time, a Power) {
	h := m.hosts[a.Computer]
	h.OS, h.Delay = respond(h, tx.text(Region(a.Computer, OSResponse)))
	asked := slices.ContainsFunc(tx.sched, func(p pending) bool {
		return p.Target == a.Computer && (p.Event == evShutdown || p.Event == evRestart)
	})
	booting := len(h.Post) > 0 && tx.text(Region(a.Computer, BootProgress)) != h.Complete
	if tx.text(Region(a.Computer, PowerRegion)) != PowerOn || h.OS == OSIgnores || asked || booting {
		return
	}
	ev, d := evShutdown, h.Shutdown
	if a.Op == Restart {
		ev = evRestart
	}
	if h.OS == OSDelays {
		d = h.Delay
	}
	if d <= 0 {
		m.answer(tx, now, a.Computer, ev)
		return
	}
	tx.sched = append(tx.sched, pending{Due: now.Add(d), Target: a.Computer, Event: ev})
}

// osText is a response as the machine holds it: its name, and a delaying one's time after it.
func osText(r Response, d time.Duration) string {
	if r == OSDelays {
		return string(r) + " " + d.String()
	}
	return string(r)
}

// respond is how h's OS answers a graceful request, as the text the machine holds says, or as configured where it
// holds none.
func respond(h Host, text string) (Response, time.Duration) {
	name, after, _ := strings.Cut(text, " ")
	switch r := Response(name); r {
	case OSDelays:
		if d, err := time.ParseDuration(after); err == nil && d > 0 {
			return r, d
		}
	case OSHonours, OSIgnores:
		return r, 0
	}
	return h.OS, h.Delay
}

// answer is the OS acting at at on a graceful request: the computer turns itself off, or resets itself, as far
// as the hardware lets it.
func (m *Core) answer(tx *txn, at time.Time, computer, ev string) {
	if ev == evShutdown {
		m.power(tx, at, Power{Computer: computer, Op: Off}, false)
		return
	}
	m.reset(tx, at, Reset{Target: computer, Class: HostReset}, false)
}

func (m *Core) boot(tx *txn, a Boot) {
	set := func(item, text string) {
		if text == "" {
			tx.drop(Region(a.Computer, item))
		} else {
			tx.put(Region(a.Computer, item), text)
		}
	}
	enabled := Once
	switch {
	case a.Disabled:
		enabled = Disabled
	case a.Continuous:
		enabled = Continuous
	}
	if a.Target == "" {
		a.Next, enabled = "", ""
	}
	set(BootTarget, a.Target)
	set(BootMode, a.Mode)
	set(BootNext, a.Next)
	set(BootEnabled, enabled)
}

// stage queues settings for a computer's next POST, or applies them now, unless the computer would then hold more
// settings, or more bytes of them, than it can. Applying them never adds to either.
func (m *Core) stage(tx *txn, a Stage) bool {
	names, size := map[string]struct{}{}, 0
	for _, class := range []KeyClass{StagedKey, SettingKey} {
		for _, k := range tx.keys(class, a.Computer) {
			name := k.Name()
			names[name] = struct{}{}
			if v, replaced := a.Settings[name]; replaced && class == StagedKey {
				size -= len(tx.text(k)) - len(v)
			}
			size += len(name) + len(tx.text(k))
		}
	}
	for name, v := range a.Settings {
		if _, staging := tx.get(Staged(a.Computer, name)); !staging {
			size += len(name) + len(v)
		}
		names[name] = struct{}{}
	}
	if len(names) > maxSettings || size > maxSettingBytes {
		return false
	}
	for _, name := range slices.Sorted(maps.Keys(a.Settings)) {
		if a.Now {
			apply(tx, a.Computer, name, a.Settings[name])
			continue
		}
		tx.put(Staged(a.Computer, name), a.Settings[name])
	}
	return true
}

// constrained names the first power constraint, by id, that refuses the request ev; "" when none does. A part
// is healthy while it is present and its power region, if it has one, is on; it is asked only of a node with AC.
func (m *Core) constrained(tx *txn, ev string) string {
	absent := func(id string) bool { _, ok := tx.get(Faulted(id, FaultAbsent)); return ok }
	for _, r := range m.pl.rules {
		if r.ev != ev || r.when != "" && absent(r.when) {
			continue
		}
		n := 0
		for _, id := range m.pl.parts {
			v, charted := tx.get(Region(id, PowerRegion))
			if m.hw.Components[id].Kind == r.kind && !absent(id) && (!charted || v.Text == PowerOn) &&
				tx.text(Region(id, HealthRegion)) != HealthCritical {
				n++
			}
		}
		if n < r.least {
			return r.id
		}
	}
	return ""
}

// progress moves a computer's boot progress to state at at, stamping when it changed; a state it holds already
// keeps its stamp.
func progress(tx *txn, computer, state string, at time.Time) {
	key := Region(computer, BootProgress)
	if v, ok := tx.get(key); ok && v.Text == state {
		return
	}
	tx.put(key, state)
	tx.put(Region(computer, BootProgressSince), at.UTC().Format(time.RFC3339Nano))
}

// countText says whether v is how a computer's resets are counted.
func countText(v string) bool {
	n, err := strconv.ParseUint(v, 10, 64)
	return err == nil && n > 0 && strconv.FormatUint(n, 10) == v
}

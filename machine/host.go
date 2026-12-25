// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine/backend"
)

// OS sets how a computer's OS answers a graceful request from now on: Delay is the time a delaying one takes.
type OS struct {
	Computer string
	Response Response
	Delay    time.Duration
}

func (a OS) form(m *Core, _ Source) (scope, bool) {
	_, hosted := m.hosts[a.Computer]
	return scope{}, hosted && slices.Contains(Responses(), a.Response) && a.Delay >= 0 &&
		(a.Response == OSDelays) == (a.Delay > 0)
}

func (a OS) do(m *Core, tx *txn, _ Source) Result {
	tx.put(statekey.Region(a.Computer, statekey.OSResponse), osText(a.Response, a.Delay))
	return Result{}
}

// boots has a computer's host begin a boot at at: its POST walks by the timers, whoever runs it, and its backend, where it has
// one, is given op, a start or a reset: a reset of no guest that runs, as after a hold or a halt, is a start.
func (m *Core) boots(tx *txn, at time.Time, computer string, op backend.Op) {
	if a := m.computers[computer].att; a != nil && !a.running {
		op = backend.Start
	}
	m.told(tx, computer, op)
	m.post(tx, at, computer)
}

// The transitions of a computer's host: a POST step, and the timers' OS acting on a graceful request.
const (
	evProgress = "boot-progress"
	evShutdown = "shutdown"
	evRestart  = "restart"
)

// quiet drops what a computer's host has in hand, but for the transitions of kept: power going away ends POST and the OS with
// it, and a start or a reset that it cuts. A flash is the part's, not its host's: a reset that
// does not take the part's power leaves it running.
func (tx *txn) quiet(computer string, kept ...string) {
	tx.sched = slices.DeleteFunc(tx.sched, func(p pending) bool {
		return p.Target == computer && p.Event != evApplyDone && !slices.Contains(kept, p.Event)
	})
}

// post starts a computer's POST at at: the settings staged for it apply, unless a fault leaves them unconsumed, and
// its boot progress takes the first state.
func (m *Core) post(tx *txn, at time.Time, computer string) {
	if len(m.hosts[computer].Post) == 0 {
		m.handover(tx, computer)
		return
	}
	_, unconsumed := tx.get(statekey.Faulted(computer, statekey.FaultUnconsumed))
	if staged := tx.keys(statekey.StagedKey, computer); !unconsumed && len(staged) > 0 {
		if armed, failing := tx.get(statekey.Faulted(computer, statekey.FaultApplyFails)); failing {
			tx.drop(statekey.Faulted(computer, statekey.FaultApplyFails))
			tx.put(statekey.Region(computer, statekey.ApplyFailed), armed.Text)
			for _, k := range staged {
				if m.hosts[computer].FailureEmpties {
					tx.drop(k)
				}
			}
		} else {
			for _, k := range staged {
				v, _ := tx.get(k)
				applySetting(tx, computer, k.Name(), v.Text)
				tx.drop(k)
			}
			tx.clear(statekey.Region(computer, statekey.ApplyFailed))
		}
	}
	m.enter(tx, at, computer, 0)
}

// messageID is the form of a message's id.
var messageID = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._]{0,127}$`)

// enter moves a computer's boot progress to the i-th state of its POST at at, and on through any held for no
// time. At the last, boot complete, the computer consumes a one-time boot request; before it, the next step is
// scheduled. A POST that finds nothing to boot ends at the no-boot state in place of boot complete. Where a backend with
// firmware runs the host the walk stops before boot complete, which the guest's firmware ends by handing over, and a step
// that no clock reaches stands for the wait; a POST that is hung stops the guest too.
func (m *Core) enter(tx *txn, at time.Time, computer string, i int) {
	post := m.hosts[computer].Post
	for ; ; i++ {
		last := i == len(post)-1
		if _, none := tx.get(statekey.Faulted(computer, statekey.FaultNoBoot)); none && last {
			m.progress(tx, computer, m.hosts[computer].NoBoot, at)
			return
		}
		if m.firmware(computer) != nil && last {
			tx.sched = append(tx.sched, pending{Due: at.Add(parked), Target: computer, Event: evProgress})
			return
		}
		m.progress(tx, computer, post[i].State, at)
		if post[i].State == m.hosts[computer].Complete {
			m.consume(tx, computer)
			m.handover(tx, computer)
			return
		}
		if tx.text(statekey.Faulted(computer, statekey.FaultPostHang)) == post[i].State {
			m.pause(tx, computer)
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
// fault. A boot that a backend's firmware runs takes only the request it was given, once, and ignores it as it was given.
func (m *Core) consume(tx *txn, computer string) {
	target := tx.text(statekey.Region(computer, statekey.BootTarget))
	if target == "" || tx.text(statekey.Region(computer, statekey.BootEnabled)) == statekey.Disabled {
		return
	}
	_, ignore := tx.get(statekey.Faulted(computer, statekey.FaultIgnoreOverride))
	if a := m.firmware(computer); a != nil {
		if requestText(target, tx.text(statekey.Region(computer, statekey.BootNext)),
			tx.text(statekey.Region(computer, statekey.BootEnabled))) != a.request ||
			tx.spent(computer) {
			return
		}
		ignore = a.ignored
		tx.give(computer, noteSpent)
	}
	tx.put(statekey.Region(computer, statekey.BootConsumed), target)
	if ignore {
		tx.put(statekey.Region(computer, statekey.BootIgnored), target)
		tx.drop(statekey.Faulted(computer, statekey.FaultIgnoreOverride))
	} else {
		tx.clear(statekey.Region(computer, statekey.BootIgnored))
	}
	tx.putOrDrop(statekey.Region(computer, statekey.BootConsumedNext), tx.text(statekey.Region(computer, statekey.BootNext)))
	if tx.text(statekey.Region(computer, statekey.BootEnabled)) == statekey.Once {
		for _, item := range []string{statekey.BootTarget, statekey.BootNext, statekey.BootEnabled} {
			tx.drop(statekey.Region(computer, item))
		}
	}
}

// spent says whether tx notes that a computer's boot takes no request any more.
func (tx *txn) spent(computer string) bool {
	return slices.ContainsFunc(tx.orders, func(o hostOrder) bool { return o.computer == computer && o.Op == noteSpent })
}

// requestText is a boot request as an attachment holds it.
func requestText(target, next, enabled string) string {
	return target + "\x00" + next + "\x00" + enabled
}

// hang sets or clears a computer's POST hang at now. A POST standing at the hung state stops there; one standing
// at a state the hang no longer holds goes on, its state held for its time again. Where a backend runs the host, the hang
// stops its guest as well, and clearing it, or moving it to where it does not hold the guest, lets the guest go. That ends the
// boot that its firmware handed over in the meantime, unless the hang moved to a state that the walk has yet to reach.
func (m *Core) hang(tx *txn, now time.Time, a Fault) {
	key := statekey.Faulted(a.Target, statekey.FaultPostHang)
	h := m.hosts[a.Target]
	at := tx.text(statekey.Region(a.Target, statekey.BootProgress))
	i := slices.IndexFunc(h.Post, func(s Step) bool { return s.State == at })
	stood := tx.text(key) == at
	if a.Clear {
		tx.drop(key)
	} else {
		tx.put(key, a.Arg)
	}
	walks := at != h.Complete && tx.text(statekey.Region(a.Target, statekey.PowerRegion)) == statekey.PowerOn &&
		!tx.busy(a.Target)
	if att := m.firmware(a.Target); att != nil {
		kept := att.handover != ""
		free := a.Clear || kept && !m.hangs(tx, a.Target) || !kept && stood && a.Arg != at
		if free {
			tx.give(a.Target, backend.Resume)
		}
		if free && kept && walks {
			tx.give(a.Target, noteDrop)
			if m.endPOST(tx, now, a.Target, att.handover == keptFound) {
				return
			}
		}
	}
	if i < 0 || !walks {
		return
	}
	stepping := tx.scheduled(a.Target, evProgress) >= 0
	switch hung := tx.text(key) == at; {
	case hung:
		tx.cancel(a.Target, evProgress)
		m.pause(tx, a.Target)
	case !stepping && h.Post[i].For > 0:
		tx.sched = append(tx.sched, pending{Due: now.Add(h.Post[i].For), Target: a.Target, Event: evProgress})
	case !stepping:
		m.enter(tx, now, a.Target, i+1)
	}
}

// step takes a computer's POST from its present state to the next at at, and says which state it reached.
func (m *Core) step(tx *txn, at time.Time, computer string) string {
	key := statekey.Region(computer, statekey.BootProgress)
	now := tx.text(key)
	m.enter(tx, at, computer, slices.IndexFunc(m.hosts[computer].Post, func(s Step) bool { return s.State == now })+1)
	return tx.text(key)
}

// requestOS hands a graceful request to a computer's OS, which acts on it at its time unless it ignores it. A computer
// that is not on, not yet booted, or whose OS already has a request in hand, takes it to no effect. The OS of a backend's
// guest is asked by a press.
func (m *Core) requestOS(tx *txn, now time.Time, a Power) {
	if m.computers[a.Computer].att != nil {
		m.press(tx, now, a)
		return
	}
	h := m.hosts[a.Computer]
	h.OS, h.Delay = respond(h, tx.text(statekey.Region(a.Computer, statekey.OSResponse)))
	if tx.text(statekey.Region(a.Computer, statekey.PowerRegion)) != statekey.PowerOn || h.OS == OSIgnores ||
		tx.requested(a.Computer) ||
		m.booting(tx, a.Computer) {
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

// requested says whether a computer's OS has a graceful request in hand.
func (tx *txn) requested(computer string) bool {
	return tx.scheduled(computer, evShutdown) >= 0 || tx.scheduled(computer, evRestart) >= 0
}

// booting says whether a computer's POST has not reached boot complete, or its host waits for its BIOS or is halted, so that no
// OS is up.
func (m *Core) booting(tx *txn, computer string) bool {
	h := m.hosts[computer]
	return tx.waiting(computer) || tx.halted(computer) || len(h.Post) > 0 &&
		tx.text(statekey.Region(computer, statekey.BootProgress)) != h.Complete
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

// requestDue is a graceful request that was in hand falling due, and the command it is the cause of: the timers' OS acts on
// it, and a backend's guest is given the press that waited for it.
func (m *Core) requestDue(tx *txn, at time.Time, computer, ev string) Command {
	if m.computers[computer].att != nil {
		tx.pressed(computer, ev == evRestart)
		op := Shutdown
		if ev == evRestart {
			op = Restart
		}
		return Command{From: Source{Kind: Scheduler}, Act: Power{Computer: computer, Op: op}}
	}
	m.answer(tx, at, computer, ev)
	guest := Source{Kind: Computer, ID: computer}
	if ev == evRestart {
		return Command{From: guest, Act: Reset{Target: computer, Class: HostReset}}
	}
	return Command{From: guest, Act: Power{Computer: computer, Op: Off}}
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

// progress moves a computer's boot progress to state at at, stamping when it changed; a state it holds already
// keeps its stamp.
func (m *Core) progress(tx *txn, computer, state string, at time.Time) {
	key := statekey.Region(computer, statekey.BootProgress)
	if v, ok := tx.get(key); ok && v.Text == state {
		return
	}
	tx.put(key, state)
	tx.put(statekey.Region(computer, statekey.BootProgressSince), m.stamp(tx, at))
}

// countText says whether v is how a computer's resets are counted.
func countText(v string) bool {
	n, err := strconv.ParseUint(v, 10, 64)
	return err == nil && n > 0 && strconv.FormatUint(n, 10) == v
}

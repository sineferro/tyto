// SPDX-License-Identifier: BSD-3-Clause

package update

import (
	"time"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

// awaited is the value of a part's choice that a Task waits for.
type awaited struct{ part, choice, value string }

// wait is a Task that runs until the machine holds what it waits for as the active value, or no longer stages it. It is no
// update: the ledger has no run of it, and it does not hold the controller.
type wait struct {
	awaited
	task Task
	// staged and active are the choice as of the batch seq.
	staged, active string
	seq            uint64
	over           chan struct{} // closed once the controller no longer waits
}

// Await gives the Task, name, that runs until the machine holds value of a part's choice, asked for at now, as its active one,
// and that ends in an exception once it no longer waits there. One that waits for that already is given again, so that no more
// Tasks wait than there are values to wait for.
func (r *Runner) Await(part, choice, value, name string, now time.Time) Task {
	r.mu.Lock()
	defer r.mu.Unlock()
	of := awaited{part, choice, value}
	if w := r.waits[of]; w != nil {
		w.catchUp(r.c.Machine)
		if !r.settled(w) {
			return r.held(w.task)
		}
	}
	t := Task{ID: r.cfg.Ledger.task(r.c.ID), Name: name, Running: true, Start: r.c.Tell(now)}
	r.add(-1, t) // of no run
	r.wait(of, t)
	return r.held(t)
}

// wait has the Task t follow the machine from how it stands until it is over with of; r.mu is held.
func (r *Runner) wait(of awaited, t Task) {
	w := &wait{awaited: of, task: t, over: make(chan struct{})}
	r.waits[of] = w
	w.read(r.c.Machine.View())
	if r.settled(w) {
		return
	}
	done := watching()
	go r.c.Guard(func() {
		defer done()
		for more := r.look(w); more != nil; more = r.look(w) {
			select {
			case <-more:
			case <-w.over:
			}
		}
	})
}

// look takes what the machine has done for w, and gives the channel that it closes once it has more, nil once w is over.
func (r *Runner) look(w *wait) <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.waits[w.awaited] != w {
		return nil
	}
	more := w.catchUp(r.c.Machine)
	if r.settled(w) {
		return nil
	}
	if more == nil {
		r.settle(w, false)
	}
	return more
}

// settled ends the Task of w where the value no longer waits, and says whether it did; r.mu is held.
func (r *Runner) settled(w *wait) bool {
	if w.staged == w.value {
		return false
	}
	r.settle(w, w.active == w.value)
	return true
}

// settle ends the Task of w, in an exception unless it is done; r.mu is held.
func (r *Runner) settle(w *wait, done bool) {
	r.drop(w)
	r.complete(w.task.ID, done)
	moved()
}

// drop has the controller no longer wait for w; r.mu is held.
func (r *Runner) drop(w *wait) {
	delete(r.waits, w.awaited)
	close(w.over)
}

func (w *wait) keys() (staged, active statekey.Key) {
	return statekey.Slot(w.part, w.choice, statekey.Pending), statekey.Slot(w.part, w.choice, statekey.Active)
}

// read has w be as the machine stands.
func (w *wait) read(view machine.Instant) {
	staged, active := w.keys()
	s, _ := view.Value(staged)
	a, _ := view.Value(active)
	w.staged, w.active, w.seq = s.Text, a.Text, view.Seq()
}

// catchUp has w take the batches of m since it last did, up to the one that ends its wait, whatever changes after that. Where m
// dropped any, it reads m as it stands. It gives the channel that m closes once it has more, nil where it never will.
func (w *wait) catchUp(m machine.Machine) <-chan struct{} {
	batches, more, whole := m.Events(w.seq)
	if !whole {
		w.read(m.View())
		return more
	}
	staged, active := w.keys()
	for _, b := range batches {
		if w.staged != w.value {
			break
		}
		for _, e := range b.Events {
			w.seq = max(w.seq, e.Seq)
			switch e.Key { // the value of one that is gone is empty
			case staged:
				w.staged = e.Value.Text
			case active:
				w.active = e.Value.Text
			}
		}
	}
	return more
}

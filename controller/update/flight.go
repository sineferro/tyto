// SPDX-License-Identifier: BSD-3-Clause

package update

import (
	"cmp"
	"maps"
	"slices"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

// The states of one image an update writes, as the machine's batches show it.
const (
	slotApplying = iota
	slotWaiting  // pending, for the reset that realises it
	slotActive
	slotEnded // its apply or its wait ended otherwise, as result says
)

// slotRun is one firmware an update flashes, the version it sets, and how far it has come.
type slotRun struct {
	component, firmware, version string
	state                        int
	// result is what an interrupted apply left: fallback, recovery or dark; "" where the image was lost otherwise.
	result string
}

// flight is an update past its transfer: verifying under a timer, applying in the machine, or waiting for the reset that
// activates it. Its Task and its run follow the machine's batches, from the state it mirrors.
type flight struct {
	run, task int
	slots     []slotRun
	phase     string
	timer     clock.Timer
	cfg       *Config
	seen      map[statekey.Key]machine.Value // the keys it follows, as of the last batch it took
	seq       uint64
	// refusal, where given, is the Task end of an update the roost refuses, which runs as one taken until it ends so, by
	// the rule by; applyFor is how long it shows the apply it never begins, where it is refused in the activate.
	refusal  *TaskEnd
	by       string
	applyFor time.Duration
	// stall is the phase an armed stall, by its id stallID, holds the update in once it reaches it, "" for none; held is
	// the phase it holds it in now, "" while it is not held.
	stall, held string
	stallID     int
	// life is that of the controller in which the update began, and reset whether the resets that the controller makes by
	// itself for it are made or given up. nudged wakes its watcher where the machine has nothing new.
	life   int
	reset  bool
	nudged chan struct{}
}

func (f *flight) stop() {
	if f.timer != nil {
		f.timer.Stop()
	}
}

func (r *Runner) source() machine.Source { return machine.Source{Kind: machine.Controller, ID: r.c.ID} }

// Take carries out an image that was judged and not refused, for the run of an update asked for at now, and gives the Task it
// made as it stands. It reports false, with the run ended as refused, where the machine does not take the image. With phases
// it is the start of a flight, whose verify ends when the node clock reaches its time. It is called in the controller's turn
// at writes, which no reset takes before it ends.
func (r *Runner) Take(run int, j Judgement, now time.Time) (Task, bool) {
	if r.cfg.Phases != nil && len(j.Writes) > 0 {
		return r.fly(run, j, now), true
	}
	for _, w := range j.Writes {
		if res := r.c.Machine.Do(machine.Command{From: r.source(), Act: w}); res.Outcome != machine.Applied {
			r.End(run, func(run *Run) { run.SHA256, run.State, run.Phase = j.SHA256, RunRefused, PhaseApply })
			return Task{}, false
		}
	}
	t := r.FinishedTask(false, nil, now)
	r.End(run, func(run *Run) {
		run.SHA256, run.State, run.Phase, run.Sets = j.SHA256, RunCompleted, PhaseDone, versions(j.Writes)
		run.Unmapped, run.Task = !j.Named, r.cfg.TaskPath(t.ID)
	})
	return t, true
}

// fly makes the Task and the flight of an update that runs in phases. An armed stall that applies to it is taken here, and
// holds it once it reaches the stall's phase.
func (r *Runner) fly(run int, j Judgement, now time.Time) Task {
	c := r.cfg
	f := &flight{run: run, task: c.Ledger.task(r.c.ID), phase: PhaseTransfer, cfg: c, nudged: make(chan struct{}, 1)}
	for _, w := range j.Writes {
		f.slots = append(f.slots, slotRun{component: w.Component, firmware: w.Firmware, version: w.Version})
	}
	f.stallID, f.stall = c.Ledger.stalled(r.c.ID, componentsOf(j.Writes), r.c.Clock.Now())
	t := Task{ID: f.task, Running: true, Start: r.c.Tell(now), Messages: slices.Clone(c.Phases.Transfer)}
	r.begin(f, t)
	c.Ledger.move(run, func(run *Run) {
		run.SHA256, run.Phase, run.Sets, run.Task = j.SHA256, PhaseTransfer, versions(j.Writes), c.TaskPath(f.task)
	})
	func() {
		r.mu.Lock()
		defer r.mu.Unlock() // a node that recovers a panic here saves the updates next
		if !r.stalls(f, PhaseTransfer) {
			r.verify(f)
		}
	}()
	return r.current(t)
}

// RefuseInPhases is Take of an image that was refused by a form that is a Task, in a service that runs in phases. The update
// runs as a taken one would, holding the controller and showing each phase's messages, and ends in the exception
// when the last phase it ran ends: a refusal in the transfer at once, in the verify or in the apply, which it never
// begins, as the verify ends, and in the activate once the apply's time has passed too. It flashes nothing.
func (r *Runner) RefuseInPhases(run int, j Judgement, now time.Time) Task {
	c, end := r.cfg, r.cfg.Refusals[j.Refusal].Task
	if end.Phase == PhaseTransfer {
		t := r.FinishedTask(true, slices.Concat(c.Phases.Transfer, end.Messages), now)
		r.End(run, func(run *Run) {
			run.SHA256, run.State, run.Phase, run.By = j.SHA256, RunRefused, PhaseTransfer, j.By
			run.Task = c.TaskPath(t.ID)
		})
		return t
	}
	f := &flight{run: run, task: c.Ledger.task(r.c.ID), phase: PhaseVerify, cfg: c, refusal: end, by: j.By}
	if end.Phase == PhaseActivate {
		f.applyFor = c.Phases.Apply.For
		for _, w := range j.Writes {
			f.applyFor = max(f.applyFor, cmp.Or(c.Rule(w.Component, w.Firmware).Apply, c.Phases.Apply.For))
		}
	}
	t := Task{ID: f.task, Running: true, Percent: 25, Start: r.c.Tell(now),
		Messages: slices.Concat(c.Phases.Transfer, c.Phases.Verify.Messages)}
	r.begin(f, t)
	c.Ledger.move(run, func(run *Run) { run.SHA256, run.Phase, run.Task = j.SHA256, PhaseVerify, c.TaskPath(f.task) })
	r.refuseAfter(f, c.Phases.Verify.For, end.Phase == PhaseActivate)
	return r.current(t)
}

// verify begins the verify of f, which ends when the node clock reaches its time; r.mu is held.
func (r *Runner) verify(f *flight) {
	ph := f.cfg.Phases
	f.phase = PhaseVerify
	r.flights++
	r.edit(f.task, func(t *Task) { t.Messages, t.Percent = append(t.Messages, ph.Verify.Messages...), 25 })
	f.cfg.Ledger.move(f.run, func(run *Run) { run.Phase = PhaseVerify })
	if r.stalls(f, PhaseVerify) {
		return
	}
	r.verifyFor(f)
}

// verifyFor has the verify of f end once its time has passed on the node clock, at once where it takes none; r.mu is
// held.
func (r *Runner) verifyFor(f *flight) {
	if d := f.cfg.Phases.Verify.For; d > 0 {
		f.timer = r.c.Clock.AfterFunc(d, func() { r.verified(f) })
		return
	}
	r.verifiedHeld(f)
}

// stalls says whether the stall of f holds it in phase, which it has reached, and holds it there if it does: its run
// marked stalled, until a clear of the stall wakes the controller. An apply it holds shows from then, though nothing
// is flashed. r.mu is held.
func (r *Runner) stalls(f *flight, phase string) bool {
	if f.stall != phase || !f.cfg.Ledger.holding(f.stallID, r.c.ID, r.wake) {
		return false
	}
	f.held = phase
	if phase == PhaseApply {
		r.applying(f)
	}
	f.cfg.Ledger.move(f.run, func(run *Run) { run.Stalled = true })
	moved()
	return true
}

// wake lets each update the controller holds stalled go on from its phase where its stall is no longer armed; a crashed
// controller's none.
func (r *Runner) wake() {
	if r.crashed.Load() {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, run := range slices.Sorted(maps.Keys(r.flying)) {
		if f := r.flying[run]; f.held != "" && !f.cfg.Ledger.armedStall(f.stallID) {
			r.resume(f)
		}
	}
}

// resume has f, which a stall held, go on from the phase it was held in: that phase runs whole from now. The controller
// is held.
func (r *Runner) resume(f *flight) {
	phase := f.held
	f.held = ""
	f.cfg.Ledger.move(f.run, func(run *Run) { run.Stalled = false })
	moved()
	switch phase {
	case PhaseTransfer:
		r.verify(f)
	case PhaseVerify:
		r.verifyFor(f)
	case PhaseApply:
		r.flash(f)
	case PhaseActivate:
		if !r.step(f) {
			f.nudged <- struct{}{}
		}
	}
}

// refuseAfter has the refused update f move on once d has passed on the node clock: into the apply it shows, or to its end.
func (r *Runner) refuseAfter(f *flight, d time.Duration, applying bool) {
	if d > 0 {
		r.arm(f, r.c.Clock.AfterFunc(d, func() { r.refusing(f, applying) }))
		return
	}
	r.refusing(f, applying)
}

// refusing moves the refused update f on: into the apply it shows without flashing, or to its exception.
func (r *Runner) refusing(f *flight, applying bool) {
	if r.showsApply(f, applying) {
		moved()
		r.refuseAfter(f, f.applyFor, false)
	}
}

// showsApply has the refused update f show its apply, where applying, or end in its exception, and says whether it applies.
func (r *Runner) showsApply(f *flight, applying bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.flying[f.run] != f:
		return false
	case applying:
		r.edit(f.task, func(t *Task) { t.Messages, t.Percent = append(t.Messages, f.cfg.Phases.Apply.Messages...), 50 })
		f.cfg.Ledger.move(f.run, func(run *Run) { run.Phase = PhaseApply })
		return true
	}
	r.edit(f.task, func(t *Task) { t.Messages = append(t.Messages, f.refusal.Messages...) })
	r.finish(f, RunRefused, f.refusal.Phase, nil)
	return false
}

// verified ends the verify of f: its images are flashed in one act, which the machine takes whole or refuses whole. The
// clock runs it at the verify's end however far an advance goes, so the apply counts from there.
func (r *Runner) verified(f *flight) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.verifiedHeld(f)
}

// verifiedHeld is verified with r.mu held. A stall of the apply flashes nothing until it is cleared.
func (r *Runner) verifiedHeld(f *flight) {
	if r.flying[f.run] != f || r.stalls(f, PhaseApply) {
		return
	}
	r.flash(f)
}

// applying has the Task and the run of f show its apply.
func (r *Runner) applying(f *flight) {
	f.phase = PhaseApply
	r.edit(f.task, func(t *Task) { t.Messages, t.Percent = append(t.Messages, f.cfg.Phases.Apply.Messages...), 50 })
	f.cfg.Ledger.move(f.run, func(run *Run) { run.Phase = PhaseApply })
}

// flash flashes the images of f, and follows the machine as they apply; r.mu is held.
func (r *Runner) flash(f *flight) {
	ph := f.cfg.Phases
	var images []machine.FlashImage
	for _, sl := range f.slots {
		images = append(images, machine.FlashImage{Component: sl.component, Firmware: sl.firmware, Version: sl.version,
			For: cmp.Or(f.cfg.Rule(sl.component, sl.firmware).Apply, ph.Apply.For)})
	}
	res := r.c.Machine.Do(machine.Command{From: r.source(), Act: machine.Flash{Images: images}})
	if res.Outcome != machine.Applied {
		r.finish(f, RunRefused, PhaseApply, nil)
		return
	}
	f.follow(r.c.Machine.View())
	if f.phase != PhaseApply {
		r.applying(f)
	}
	moved()
	if !r.step(f) {
		r.goWatch(f)
	}
}

// follow has f mirror the keys of its images as view holds them, and take its later batches from there.
func (f *flight) follow(view machine.Instant) {
	f.seen, f.seq = map[statekey.Key]machine.Value{}, view.Seq()
	for _, k := range f.keys() {
		if v, ok := view.Value(k); ok {
			f.seen[k] = v
		}
	}
	f.judge()
}

// keys are the machine keys whose changes say how the images of f fare.
func (f *flight) keys() []statekey.Key {
	var out []statekey.Key
	for _, sl := range f.slots {
		out = append(out, statekey.Slot(sl.component, sl.firmware, statekey.Applying),
			statekey.Slot(sl.component, sl.firmware, statekey.Pending), statekey.Slot(sl.component, sl.firmware, statekey.Active),
			statekey.Faulted(sl.component, statekey.FaultDark), statekey.Faulted(sl.component, statekey.FaultFallback))
	}
	return out
}

// take applies a batch to what f mirrors, and moves its images on as the state after the batch says: an interrupt's
// outcome is in the batch that ended the apply, whatever changes after it.
func (f *flight) take(b machine.Batch) {
	keys := f.keys()
	for _, e := range b.Events {
		f.seq = max(f.seq, e.Seq)
		switch {
		case !slices.Contains(keys, e.Key):
		case e.Gone:
			delete(f.seen, e.Key)
		default:
			f.seen[e.Key] = e.Value
		}
	}
	f.judge()
}

// judge moves each image on as what f mirrors says.
func (f *flight) judge() {
	holds := func(k statekey.Key, version string) bool {
		v, ok := f.seen[k]
		return ok && (version == "" || v.Text == version)
	}
	for i := range f.slots {
		sl := &f.slots[i]
		pending := holds(statekey.Slot(sl.component, sl.firmware, statekey.Pending), sl.version)
		active := holds(statekey.Slot(sl.component, sl.firmware, statekey.Active), sl.version)
		switch sl.state {
		case slotApplying:
			recovery := f.cfg.Rule(sl.component, sl.firmware).Recovery
			switch {
			case holds(statekey.Slot(sl.component, sl.firmware, statekey.Applying), sl.version):
			case holds(statekey.Faulted(sl.component, statekey.FaultDark), ""):
				sl.state, sl.result = slotEnded, "dark"
			case holds(statekey.Faulted(sl.component, statekey.FaultFallback), ""):
				sl.state, sl.result = slotEnded, "fallback"
			case recovery != "" && recovery != sl.version &&
				holds(statekey.Slot(sl.component, sl.firmware, statekey.Active), recovery):
				sl.state, sl.result = slotEnded, "recovery"
			case pending:
				sl.state = slotWaiting
			case active:
				sl.state = slotActive
			default:
				sl.state = slotEnded
			}
		case slotWaiting:
			switch {
			case pending:
			case active:
				sl.state = slotActive
			default:
				sl.state = slotEnded
			}
		}
	}
}

// goWatch has a watcher follow f.
func (r *Runner) goWatch(f *flight) {
	done := watching()
	go r.c.Guard(func() {
		defer done()
		for more := r.watch(f); more != nil; more = r.watch(f) {
			r.await(f, more)
		}
	})
}

// watch takes the machine's batches for f so far, and gives the channel the machine closes once it has more, nil once the
// update has ended. Where the machine dropped batches it never read, it reads the machine as it stands.
func (r *Runner) watch(f *flight) <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.flying[f.run] != f {
		return nil
	}
	batches, more, whole := r.c.Machine.Events(f.seq)
	if whole {
		for _, b := range batches {
			f.take(b)
		}
	} else {
		f.follow(r.c.Machine.View())
	}
	if r.step(f) {
		return nil
	}
	if more == nil {
		r.finish(f, RunAbandoned, f.phase, nil)
	}
	return more
}

// step moves f on as far as its images have come, and says whether the update has ended or is no longer this
// controller's; r.mu is held.
func (r *Runner) step(f *flight) bool {
	if r.flying[f.run] != f {
		return true
	}
	if f.held != "" {
		return false
	}
	has := func(state int) bool {
		return slices.ContainsFunc(f.slots, func(sl slotRun) bool { return sl.state == state })
	}
	if f.phase == PhaseApply {
		if has(slotApplying) {
			return false
		}
		for _, sl := range f.slots {
			if sl.result != "" {
				r.finish(f, RunInterrupted, PhaseApply, &Outcome{sl.component, sl.firmware, sl.result})
				return true
			}
		}
		switch {
		case has(slotEnded):
			r.finish(f, RunAbandoned, PhaseApply, nil)
			return true
		case !has(slotWaiting):
			r.finish(f, RunCompleted, PhaseDone, nil)
			return true
		}
		f.phase = PhaseActivate
		r.flights--
		r.edit(f.task, func(t *Task) {
			t.Messages, t.Percent = append(t.Messages, f.cfg.Phases.Activate...), 75
			t.State = f.cfg.Phases.ActivateState
		})
		f.cfg.Ledger.move(f.run, func(run *Run) { run.Phase = PhaseActivate })
		moved()
		if r.stalls(f, PhaseActivate) {
			return false
		}
	}
	if f.cfg.Phases.TaskAtApply {
		r.complete(f.task, true)
	}
	switch {
	case has(slotWaiting):
		return false
	case has(slotEnded):
		r.finish(f, RunAbandoned, PhaseActivate, nil)
	default:
		r.finish(f, RunCompleted, PhaseDone, nil)
	}
	return true
}

// complete ends Task id now, in an exception unless it is done; one that ended before the update did stays as it is. r.mu is
// held.
func (r *Runner) complete(id int, done bool) {
	r.edit(id, func(t *Task) {
		if !t.Running {
			return
		}
		t.Running, t.Exception, t.End = false, !done, r.c.Tell(r.c.Clock.Now())
		if done {
			t.Percent = 100
		}
	})
}

// finish ends the update of f as state in phase, with the Task and the run; r.mu is held.
func (r *Runner) finish(f *flight, state, phase string, out *Outcome) {
	delete(r.flying, f.run)
	r.letGo(f.run)
	if f.phase == PhaseVerify || f.phase == PhaseApply {
		r.flights--
	}
	f.stop()
	r.complete(f.task, state == RunCompleted)
	f.cfg.Ledger.end(f.run, r.c.Clock.Now(), func(run *Run) {
		run.State, run.Phase, run.Outcome, run.Stalled = state, phase, out, false
		if f.refusal != nil {
			run.By = f.by
		}
	})
	moved()
}

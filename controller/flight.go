// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"cmp"
	"maps"
	"slices"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/machine"
)

// Phases are the phases an update that sets versions runs in, on the node clock. The transfer is the request, and takes
// no time of its own; the update is verified for Verify.For, then each firmware it sets is flashed, for its rule's time
// or Apply.For, and it waits to be activated by the reset that realises its images. Each phase adds its messages, by id,
// to the update's Task.
type Phases struct {
	Transfer, Activate []string
	Verify, Apply      PhaseTime
	// LockReset and LockWrites refuse, in the Busy form, the controller's Manager reset and every other write but the
	// update's own while an update verifies or applies.
	LockReset, LockWrites bool
}

// PhaseTime is a phase that takes For, and the messages it shows.
type PhaseTime struct {
	For      time.Duration
	Messages []string
}

// FlashRule is what the rule of one firmware says of flashing it: the time it takes, where it is not the update's own, and
// the version its part reads once an interrupted flash has left it in recovery, where the rule says it does.
type FlashRule struct {
	Apply    time.Duration
	Recovery string
}

const maxPhase = time.Hour

func (p *Phases) valid() bool {
	return p.Verify.For >= 0 && p.Verify.For <= maxPhase && p.Apply.For >= 0 && p.Apply.For <= maxPhase &&
		len(slices.Concat(p.Transfer, p.Verify.Messages, p.Apply.Messages, p.Activate)) <= maxTaskMessages
}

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
	// waited is whether the image ended after it landed, in the activate phase.
	waited bool
}

// flight is an update past its transfer: verifying under a timer, applying in the machine, or waiting for the reset that
// activates it. Its Task and its run follow the machine's batches, from the state it mirrors.
type flight struct {
	run, task int
	slots     []slotRun
	phase     string
	timer     clock.Timer
	cfg       *Update
	seen      map[machine.Key]machine.Value // the keys it follows, as of the last batch it took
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
}

func (f *flight) stop() {
	if f.timer != nil {
		f.timer.Stop()
	}
}

func (s *Sim) source() machine.Source { return machine.Source{Kind: machine.Controller, ID: s.id} }

// phased answers an update whose image sets versions: it makes the Task and the flight, whose verify ends when the node
// clock reaches its time, and answers with the Task as it stands. It runs in the controller's turn at writes, which no
// reset takes before it ends. An armed stall that applies to it is taken here, and holds it once it reaches the stall's
// phase.
func (s *Sim) phased(id int, digest string, writes []machine.WriteSlot, now time.Time) Answer {
	u := s.writeRules.Update
	f := &flight{run: id, task: u.Ledger.task(s.id), phase: PhaseTransfer, cfg: u}
	for _, w := range writes {
		f.slots = append(f.slots, slotRun{component: w.Component, firmware: w.Firmware, version: w.Version})
	}
	f.stallID, f.stall = u.Ledger.stalled(s.id, componentsOf(writes), s.clk.Now())
	t := task{id: f.task, running: true, start: s.clock.tell(now), messages: slices.Clone(u.Phases.Transfer)}
	s.updates.begin(f, t)
	u.Ledger.move(id, func(run *Run) {
		run.SHA256, run.Phase, run.Sets, run.Task = digest, PhaseTransfer, slotVersions(writes), taskPath(u.Collection, f.task)
	})
	func() {
		s.updates.mu.Lock()
		defer s.updates.mu.Unlock() // a node that recovers a panic here saves the updates next
		if !s.stalls(s.updates, f, PhaseTransfer) {
			s.verify(s.updates, f)
		}
	}()
	return s.accepted(s.updates.current(t), now)
}

// verify begins the verify of f, which ends when the node clock reaches its time; the controller is held.
func (s *Sim) verify(u *updating, f *flight) {
	ph := f.cfg.Phases
	f.phase = PhaseVerify
	u.flights++
	u.edit(f.task, func(t *task) { t.messages, t.percent = append(t.messages, ph.Verify.Messages...), 25 })
	f.cfg.Ledger.move(f.run, func(run *Run) { run.Phase = PhaseVerify })
	if s.stalls(u, f, PhaseVerify) {
		return
	}
	s.verifyFor(u, f)
}

// verifyFor has the verify of f end once its time has passed on the node clock, at once where it takes none; the
// controller is held.
func (s *Sim) verifyFor(u *updating, f *flight) {
	if d := f.cfg.Phases.Verify.For; d > 0 {
		f.timer = s.clk.AfterFunc(d, func() { s.verified(f) })
		return
	}
	s.verifiedHeld(u, f)
}

// stalls says whether the stall of f holds it in phase, which it has reached, and holds it there if it does: its run
// marked stalled, until a clear of the stall wakes the controller. An apply it holds shows from then, though nothing
// is flashed. The controller is held.
func (s *Sim) stalls(u *updating, f *flight, phase string) bool {
	if f.stall != phase || !f.cfg.Ledger.holding(f.stallID, s.id, s.wake) {
		return false
	}
	f.held = phase
	if phase == PhaseApply {
		s.applying(f)
	}
	f.cfg.Ledger.move(f.run, func(run *Run) { run.Stalled = true })
	moved()
	return true
}

// wake lets each update the controller holds stalled go on from its phase where its stall is no longer armed; a crashed
// controller's none.
func (s *Sim) wake() {
	if s.crashed.Load() {
		return
	}
	u := s.updates
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, run := range slices.Sorted(maps.Keys(u.flying)) {
		if f := u.flying[run]; f.held != "" && !f.cfg.Ledger.armedStall(f.stallID) {
			s.resume(u, f)
		}
	}
}

// resume has f, which a stall held, go on from the phase it was held in: that phase runs whole from now. The controller
// is held.
func (s *Sim) resume(u *updating, f *flight) {
	phase := f.held
	f.held = ""
	f.cfg.Ledger.move(f.run, func(run *Run) { run.Stalled = false })
	moved()
	switch phase {
	case PhaseTransfer:
		s.verify(u, f)
	case PhaseVerify:
		s.verifyFor(u, f)
	case PhaseApply:
		s.flash(u, f)
	case PhaseActivate:
		s.step(u, f)
	}
}

// refusedInPhases answers an update the roost refuses as end says, by the rule by, in a service that runs in phases. It
// runs as a taken update would, holding the controller and showing each phase's messages, and ends in the exception
// when the last phase it ran ends: a refusal in the transfer at once, in the verify or in the apply, which it never
// begins, as the verify ends, and in the activate once the apply's time has passed too. It flashes nothing.
func (s *Sim) refusedInPhases(id int, digest, by string, end TaskEnd, writes []machine.WriteSlot, now time.Time) Answer {
	u := s.writeRules.Update
	if end.Phase == PhaseTransfer {
		t := s.finishedTask(true, slices.Concat(u.Phases.Transfer, end.Messages), now)
		s.end(id, s.clk.Now(), func(run *Run) {
			run.SHA256, run.State, run.Phase, run.By = digest, RunRefused, PhaseTransfer, by
			run.Task = taskPath(u.Collection, t.id)
		})
		return s.accepted(t, now)
	}
	f := &flight{run: id, task: u.Ledger.task(s.id), phase: PhaseVerify, cfg: u, refusal: &end, by: by}
	if end.Phase == PhaseActivate {
		f.applyFor = u.Phases.Apply.For
		for _, w := range writes {
			f.applyFor = max(f.applyFor, cmp.Or(u.Rule(w.Component, w.Firmware).Apply, u.Phases.Apply.For))
		}
	}
	t := task{id: f.task, running: true, percent: 25, start: s.clock.tell(now),
		messages: slices.Concat(u.Phases.Transfer, u.Phases.Verify.Messages)}
	s.updates.begin(f, t)
	u.Ledger.move(id, func(run *Run) { run.SHA256, run.Phase, run.Task = digest, PhaseVerify, taskPath(u.Collection, f.task) })
	s.refuseAfter(f, u.Phases.Verify.For, end.Phase == PhaseActivate)
	return s.accepted(s.updates.current(t), now)
}

// refuseAfter has the refused update f move on once d has passed on the node clock: into the apply it shows, or to its end.
func (s *Sim) refuseAfter(f *flight, d time.Duration, applying bool) {
	if d > 0 {
		s.updates.arm(f, s.clk.AfterFunc(d, func() { s.refusing(f, applying) }))
		return
	}
	s.refusing(f, applying)
}

// refusing moves the refused update f on: into the apply it shows without flashing, or to its exception.
func (s *Sim) refusing(f *flight, applying bool) {
	if s.showsApply(f, applying) {
		moved()
		s.refuseAfter(f, f.applyFor, false)
	}
}

// showsApply has the refused update f show its apply, where applying, or end in its exception, and says whether it applies.
func (s *Sim) showsApply(f *flight, applying bool) bool {
	u := s.updates
	u.mu.Lock()
	defer u.mu.Unlock()
	switch {
	case u.flying[f.run] != f:
		return false
	case applying:
		u.edit(f.task, func(t *task) { t.messages, t.percent = append(t.messages, f.cfg.Phases.Apply.Messages...), 50 })
		f.cfg.Ledger.move(f.run, func(run *Run) { run.Phase = PhaseApply })
		return true
	}
	u.edit(f.task, func(t *task) { t.messages = append(t.messages, f.refusal.Messages...) })
	s.finish(u, f, RunRefused, f.refusal.Phase, nil)
	return false
}

// begin holds the flight f and its Task t; one past its transfer counts among the flights.
// held is a copy of the Tasks, none where u is nil.
func (u *updating) held() []task {
	if u == nil {
		return nil
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Clone(u.tasks)
}

func (u *updating) begin(f *flight, t task) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.flying == nil {
		u.flying = map[int]*flight{}
	}
	u.flying[f.run] = f
	if f.phase != PhaseTransfer {
		u.flights++
	}
	u.add(t)
}

// stalled says whether a stall holds an update of the controller, which keeps it busy whatever the phase; the controller
// is held.
func (u *updating) stalled() bool {
	return slices.ContainsFunc(slices.Collect(maps.Values(u.flying)), func(f *flight) bool { return f.held != "" })
}

// add holds t, and drops the oldest Task that has ended, or the oldest, past the most held.
func (u *updating) add(t task) {
	u.tasks = append(u.tasks, t)
	if len(u.tasks) > maxTasks {
		i := slices.IndexFunc(u.tasks, func(t task) bool { return !t.running })
		u.tasks = slices.Delete(u.tasks, max(i, 0), max(i, 0)+1)
	}
}

// arm has the flight stopped, with its timer, when a reset or a move ends its verify.
func (u *updating) arm(f *flight, timer clock.Timer) {
	u.mu.Lock()
	defer u.mu.Unlock()
	f.timer = timer
}

// current is the Task as the controller holds it now, or t where it holds none.
func (u *updating) current(t task) task {
	u.mu.Lock()
	defer u.mu.Unlock()
	if i := slices.IndexFunc(u.tasks, func(x task) bool { return x.id == t.id }); i >= 0 {
		return u.tasks[i]
	}
	return t
}

// edit changes Task id where the controller holds it; the controller is held.
func (u *updating) edit(id int, set func(*task)) {
	if i := slices.IndexFunc(u.tasks, func(t task) bool { return t.id == id }); i >= 0 {
		set(&u.tasks[i])
	}
}

// verified ends the verify of f: its images are flashed in one act, which the machine takes whole or refuses whole. The
// clock runs it at the verify's end however far an advance goes, so the apply counts from there.
func (s *Sim) verified(f *flight) {
	u := s.updates
	u.mu.Lock()
	defer u.mu.Unlock()
	s.verifiedHeld(u, f)
}

// verifiedHeld is verified with the controller held. A stall of the apply flashes nothing until it is cleared.
func (s *Sim) verifiedHeld(u *updating, f *flight) {
	if u.flying[f.run] != f || s.stalls(u, f, PhaseApply) {
		return
	}
	s.flash(u, f)
}

// applying has the Task and the run of f show its apply.
func (s *Sim) applying(f *flight) {
	f.phase = PhaseApply
	s.updates.edit(f.task, func(t *task) { t.messages, t.percent = append(t.messages, f.cfg.Phases.Apply.Messages...), 50 })
	f.cfg.Ledger.move(f.run, func(run *Run) { run.Phase = PhaseApply })
}

// flash flashes the images of f, and follows the machine as they apply; the controller is held.
func (s *Sim) flash(u *updating, f *flight) {
	ph := f.cfg.Phases
	var images []machine.FlashImage
	for _, sl := range f.slots {
		images = append(images, machine.FlashImage{Component: sl.component, Firmware: sl.firmware, Version: sl.version,
			For: cmp.Or(f.cfg.Rule(sl.component, sl.firmware).Apply, ph.Apply.For)})
	}
	if r := s.m.Do(machine.Command{From: s.source(), Act: machine.Flash{Images: images}}); r.Outcome != machine.Applied {
		s.finish(u, f, RunRefused, PhaseApply, nil)
		return
	}
	f.follow(s.m.View())
	if f.phase != PhaseApply {
		s.applying(f)
	}
	moved()
	if !s.step(u, f) {
		s.goWatch(u, f)
	}
}

// follow has f mirror the keys of its images as view holds them, and take its later batches from there.
func (f *flight) follow(view machine.Instant) {
	f.seen, f.seq = map[machine.Key]machine.Value{}, view.Seq()
	for _, k := range f.keys() {
		if v, ok := view.Value(k); ok {
			f.seen[k] = v
		}
	}
	f.judge()
}

// keys are the machine keys whose changes say how the images of f fare.
func (f *flight) keys() []machine.Key {
	var out []machine.Key
	for _, sl := range f.slots {
		out = append(out, machine.Slot(sl.component, sl.firmware, machine.Applying),
			machine.Slot(sl.component, sl.firmware, machine.Pending), machine.Slot(sl.component, sl.firmware, machine.Active),
			machine.Faulted(sl.component, machine.FaultDark), machine.Faulted(sl.component, machine.FaultFallback))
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
	holds := func(k machine.Key, version string) bool {
		v, ok := f.seen[k]
		return ok && (version == "" || v.Text == version)
	}
	for i := range f.slots {
		sl := &f.slots[i]
		pending := holds(machine.Slot(sl.component, sl.firmware, machine.Pending), sl.version)
		active := holds(machine.Slot(sl.component, sl.firmware, machine.Active), sl.version)
		switch sl.state {
		case slotApplying:
			recovery := f.cfg.Rule(sl.component, sl.firmware).Recovery
			switch {
			case holds(machine.Slot(sl.component, sl.firmware, machine.Applying), sl.version):
			case holds(machine.Faulted(sl.component, machine.FaultDark), ""):
				sl.state, sl.result = slotEnded, "dark"
			case holds(machine.Faulted(sl.component, machine.FaultFallback), ""):
				sl.state, sl.result = slotEnded, "fallback"
			case recovery != "" && recovery != sl.version &&
				holds(machine.Slot(sl.component, sl.firmware, machine.Active), recovery):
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
				sl.state, sl.waited = slotEnded, true
			}
		}
	}
}

// goWatch has a watcher follow f.
func (s *Sim) goWatch(u *updating, f *flight) {
	done := watching()
	go s.guard(func() {
		defer done()
		for more := s.watch(u, f); more != nil; more = s.watch(u, f) {
			<-more
		}
	})
}

// watch takes the machine's batches for f so far, and gives the channel the machine closes once it has more, nil once the
// update has ended. Where the machine dropped batches it never read, it reads the machine as it stands.
func (s *Sim) watch(u *updating, f *flight) <-chan struct{} {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.flying[f.run] != f {
		return nil
	}
	batches, more, whole := s.m.Events(f.seq)
	if whole {
		for _, b := range batches {
			f.take(b)
		}
	} else {
		f.follow(s.m.View())
	}
	if s.step(u, f) {
		return nil
	}
	if more == nil {
		s.finish(u, f, RunAbandoned, f.phase, nil)
	}
	return more
}

// step moves f on as far as its images have come, and says whether the update has ended or is no longer this
// controller's; the controller is held.
func (s *Sim) step(u *updating, f *flight) bool {
	if u.flying[f.run] != f {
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
				s.finish(u, f, RunInterrupted, PhaseApply, &RunOutcome{sl.component, sl.firmware, sl.result})
				return true
			}
		}
		switch {
		case has(slotEnded):
			s.finish(u, f, RunAbandoned, PhaseApply, nil)
			return true
		case !has(slotWaiting):
			s.finish(u, f, RunCompleted, PhaseDone, nil)
			return true
		}
		f.phase = PhaseActivate
		u.flights--
		u.edit(f.task, func(t *task) { t.messages, t.percent = append(t.messages, f.cfg.Phases.Activate...), 75 })
		f.cfg.Ledger.move(f.run, func(run *Run) { run.Phase = PhaseActivate })
		moved()
		if s.stalls(u, f, PhaseActivate) {
			return false
		}
	}
	switch {
	case has(slotWaiting):
		return false
	case has(slotEnded):
		s.finish(u, f, RunAbandoned, PhaseActivate, nil)
	default:
		s.finish(u, f, RunCompleted, PhaseDone, nil)
	}
	return true
}

// finish ends the update of f as state in phase, with the Task and the run; the controller is held.
func (s *Sim) finish(u *updating, f *flight, state, phase string, out *RunOutcome) {
	delete(u.flying, f.run)
	u.letGo(f.run)
	if f.phase == PhaseVerify || f.phase == PhaseApply {
		u.flights--
	}
	f.stop()
	now := s.clk.Now()
	u.edit(f.task, func(t *task) {
		t.running, t.exception, t.end = false, state != RunCompleted, s.clock.tell(now)
		if !t.exception {
			t.percent = 100
		}
	})
	f.cfg.Ledger.end(f.run, now, func(run *Run) {
		run.State, run.Phase, run.Outcome, run.Stalled = state, phase, out, false
		if f.refusal != nil {
			run.By = f.by
		}
	})
	moved()
}

// abandon ends the runs of the updates a reset or a move took the verify from.
func (s *Sim) abandon(fs []*flight) {
	for _, f := range fs {
		f.cfg.Ledger.end(f.run, s.clk.Now(), func(run *Run) { run.State, run.Stalled = RunAbandoned, false })
		moved()
	}
}

// carryUpdates has the controller go on with the updates of from, the one it replaces: its Tasks, and the updates that
// were applying or awaiting their activation, which are the machine's and which it follows on its own machine from the
// state the move carried over. Those that were verifying are abandoned, with their Tasks. A controller that takes no
// updates still follows them to their end, holding no Task of them.
func (s *Sim) carryUpdates(from *Sim) {
	old := cmp.Or(from.updates, from.carried)
	if old == nil {
		return
	}
	u := s.updates
	if u == nil {
		// Kept, so that a controller that replaces this one in turn finds them.
		if s.carried == nil {
			s.carried = newUpdating()
		}
		u = s.carried
	}
	old.mu.Lock()
	tasks, epoch := slices.Clone(old.tasks), old.epoch
	abandoned := old.unlanded()
	var going []*flight
	for id, f := range old.flying {
		if f.phase == PhaseApply {
			old.flights--
		}
		// What landed before the move is in the batches of the machine left, which the next one does not hold.
		if batches, _, whole := from.m.Events(f.seq); whole {
			for _, b := range batches {
				f.take(b)
			}
		} else {
			// The history no longer holds them: the machine left as it stands says how they fared.
			f.follow(from.m.View())
		}
		going = append(going, f)
		delete(old.flying, id)
	}
	old.mu.Unlock()
	for _, f := range abandoned {
		tasks = slices.DeleteFunc(tasks, func(t task) bool { return t.id == f.task })
	}
	u.mu.Lock()
	u.tasks, u.epoch = tasks, epoch
	var next []*flight
	for _, f := range going {
		// A stall is the memory of the controller left, which the next does not hold.
		g := &flight{run: f.run, task: f.task, slots: slices.Clone(f.slots), phase: f.phase, cfg: f.cfg}
		if f.held != "" {
			f.cfg.Ledger.move(f.run, func(run *Run) { run.Stalled = false })
			moved()
		}
		if u.flying == nil {
			u.flying = map[int]*flight{}
		}
		u.flying[g.run] = g
		if g.phase == PhaseApply {
			u.flights++
		}
		next = append(next, g)
	}
	u.mu.Unlock()
	s.abandon(abandoned)
	for _, g := range next {
		u.mu.Lock()
		g.follow(s.m.View())
		done := s.step(u, g)
		u.mu.Unlock()
		if !done {
			s.goWatch(u, g)
		}
	}
}

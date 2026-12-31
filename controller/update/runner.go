// SPDX-License-Identifier: BSD-3-Clause

package update

import (
	"context"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/tyto/machine"
)

// Controller is what a Runner needs of the controller whose updates it runs.
type Controller struct {
	ID      string // its id on the machine
	Machine machine.Machine
	Clock   clock.Clock // the node's
	// Tell is the time that its own clock shows at one of the node's. It is called with the Runner's lock held.
	Tell func(time.Time) time.Time
	// Guard runs each goroutine of the Runner's and takes a panic in it.
	Guard func(func())
	// Itself runs what the controller does by itself, as a request's write is run. Where the controller is down it runs nothing:
	// one that comes up again with no reset still remembers the update, and is asked again as the machine moves on. Reset makes a
	// reset, its own or its computer's, as one a client asks for is made.
	Itself func(func())
	Reset  func(machine.Reset) machine.Result
	// Refusal is the id of the message that a write is answered with where the machine refuses it so, "" where that has none.
	Refusal func(machine.Result) string
	// Stops says whether something refuses, by now, an update that was taken before its image came, and the ids of the messages
	// that say what. It is called in the controller's turn at writes, and not with the Runner's lock held.
	Stops func() (messages []string, stopped bool)
}

// Runner runs the updates of one controller and holds its Tasks. Its lock is held over a flash, and so over the hooks that the
// machine runs in it, and is taken before the Ledger's: no hook, and nothing that holds the Ledger's, may call a Runner.
type Runner struct {
	c   Controller
	cfg *Config // nil for a Runner that only follows what it took on from another
	// crashed is set by a crash: a Crash that panicked may leave an update held, which no clear may wake.
	crashed atomic.Bool

	mu sync.Mutex
	// flying are the updates past their transfer, by run, and flights how many of them are not yet applied: until
	// they are the controller is busy.
	flying  map[int]*flight
	flights int
	epoch   int // counts the lives a reset ended, so that an update begun in one is not finished in the next
	// claimed is the run whose update holds the controller, or 0 for none, and claimedIn the life it began in: one a
	// reset overtook holds nothing.
	claimed, claimedIn int
	tasks              []Task
	asked              map[int]*Payload // what the Task of a run is to show of its request, by the run, until there is one
	waits              map[awaited]*wait
	// stops end the fetches under way, by the order they began in.
	stops    map[int]context.CancelFunc
	nextStop int
}

// Task is one Task a controller made for an update it answered. One that runs has no end yet, and has done Percent of
// its phases.
type Task struct {
	ID         int
	Name       string // what it is of, "" for an update
	Running    bool
	Percent    int
	Exception  bool
	Messages   []string
	State      string    // the TaskState while it runs, "" for Running
	Start, End time.Time // on the controller's clock as it then was
	Payload    *Payload  // the request that made it
}

// maxTasks is the most Tasks a controller holds, the oldest finished dropped first.
const maxTasks = 16

// New is a Runner of c's updates as cfg says, which may be nil for one that only takes on another's.
func New(c Controller, cfg *Config) *Runner {
	return &Runner{c: c, cfg: cfg, flying: map[int]*flight{}, asked: map[int]*Payload{}, waits: map[awaited]*wait{},
		stops: map[int]context.CancelFunc{}}
}

// Begin opens the run of an update asked for at now, in its transfer, and gives its id.
func (r *Runner) Begin(target string, now time.Time) (run int) {
	return r.cfg.Ledger.begin(r.c.ID, target, now)
}

// Show has the Task that the update of run comes to hold p.
func (r *Runner) Show(run int, p *Payload) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.asked[run] = p
}

// End ends a run as set says, once the controller has let go of any claim it holds, so that one who sees it ended may begin
// another update at once.
func (r *Runner) End(run int, set func(*Run)) {
	r.mu.Lock()
	r.letGo(run)
	delete(r.asked, run)
	r.mu.Unlock()
	r.cfg.Ledger.end(run, r.c.Clock.Now(), set)
}

// Claim says whether the controller was free to begin the update of run, and holds it for run if it was.
func (r *Runner) Claim(run int) (epoch int, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.claimed != 0 && r.claimedIn == r.epoch || r.flights > 0 || r.stalled() || r.restarting() {
		return 0, false
	}
	r.claimed, r.claimedIn = run, r.epoch
	return r.epoch, true
}

// Release lets go of the claim run holds, if it holds one.
func (r *Runner) Release(run int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.letGo(run)
}

// letGo is Release with r.mu held.
func (r *Runner) letGo(run int) {
	if r.claimed == run {
		r.claimed = 0
	}
}

// Flashing says whether an update holds the controller in its verify or its apply.
func (r *Runner) Flashing() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.flights > 0
}

// Lives is how many lives of the controller a reset has ended.
func (r *Runner) Lives() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.epoch
}

// Hold has stop called if a reset ends the life epoch, at once if it already has, and gives what lets go of it.
func (r *Runner) Hold(epoch int, stop context.CancelFunc) (release func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.epoch != epoch {
		stop()
		return func() {}
	}
	r.nextStop++
	id := r.nextStop
	r.stops[id] = stop
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		delete(r.stops, id)
	}
}

// Reset ends every Task and every update under way: a reset takes the controller's memory of them, and of every stall. It
// abandons the updates nothing of which had reached the machine; those applying or awaiting their activation are the
// machine's, and go on to their end, one a stall held moving on at once as far as its images have come.
func (r *Runner) Reset() {
	r.abandon(r.lost())
}

// lost is Reset with r.mu held, which gives the updates it abandons. A panic lets go of the controller: a
// crash restart goes on past one, and a stall-clear then wakes this controller.
func (r *Runner) lost() []*flight {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.forget()
	out := r.unlanded()
	for _, run := range slices.Sorted(maps.Keys(r.flying)) {
		if f := r.flying[run]; f.held != "" {
			f.held = ""
			f.cfg.Ledger.move(f.run, func(run *Run) { run.Stalled = false })
			moved()
			r.step(f)
		}
	}
	return out
}

// forget ends a life of the controller: its Tasks with what they wait for, and the fetches under way; r.mu is held.
func (r *Runner) forget() {
	r.epoch++
	r.tasks = nil
	for _, w := range r.waits {
		r.drop(w)
	}
	for _, stop := range r.stops {
		stop()
	}
}

// Discard ends every Task and abandons every update under way, those with images in the machine too: its state is about to
// be replaced by one saved, which is of none of them.
func (r *Runner) Discard() {
	r.abandon(r.discarded())
}

// discarded is Discard, but for the runs of the updates it gives.
func (r *Runner) discarded() []*flight {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.forget()
	out := slices.Collect(maps.Values(r.flying))
	for _, f := range out {
		f.stop()
	}
	clear(r.flying)
	r.flights = 0
	return out
}

// Crash is Reset for a controller that crashed, whose stalls hold nothing from then. What replaces it takes on none of the
// updates.
func (r *Runner) Crash() {
	r.crashed.Store(true)
	r.Reset()
}

// unlanded takes from the controller each update nothing of which has reached the machine, and gives them: one in its
// transfer or its verify, or held in its apply before its flash. r.mu is held.
func (r *Runner) unlanded() []*flight {
	var out []*flight
	for id, f := range r.flying {
		if f.phase == PhaseTransfer || f.phase == PhaseVerify || f.held == PhaseApply {
			unlanding()
			f.stop()
			delete(r.flying, id)
			if f.phase != PhaseTransfer {
				r.flights--
			}
			out = append(out, f)
		}
	}
	return out
}

// abandon ends the runs of the updates that a reset, a move or a restore took from the controller.
func (r *Runner) abandon(fs []*flight) {
	for _, f := range fs {
		f.cfg.Ledger.end(f.run, r.c.Clock.Now(), func(run *Run) { run.State, run.Stalled = RunAbandoned, false })
		moved()
	}
}

// Carry has the controller go on with the updates of from, whose controller it replaces: its Tasks, what they wait for, and the
// updates that were applying or awaiting their activation, which are the machine's and which it follows on its own machine from
// the state the move carried over. Those that were verifying are abandoned, with their Tasks.
func (r *Runner) Carry(from *Runner) {
	from.mu.Lock()
	var waiting []*wait
	for _, w := range from.waits {
		w.catchUp(from.c.Machine)
		if !from.settled(w) {
			from.drop(w)
			waiting = append(waiting, w)
		}
	}
	tasks, epoch := slices.Clone(from.tasks), from.epoch
	abandoned := from.unlanded()
	var going []*flight
	for id, f := range from.flying {
		if f.phase == PhaseApply {
			from.flights--
		}
		// What landed before the move is in the batches of the machine left, which the next one does not hold.
		if batches, _, whole := from.c.Machine.Events(f.seq); whole {
			for _, b := range batches {
				f.take(b)
			}
		} else {
			// The history no longer holds them: the machine left as it stands says how they fared.
			f.follow(from.c.Machine.View())
		}
		going = append(going, f)
		delete(from.flying, id)
	}
	from.mu.Unlock()
	for _, f := range abandoned {
		tasks = slices.DeleteFunc(tasks, func(t Task) bool { return t.ID == f.task })
	}
	r.mu.Lock()
	r.tasks, r.epoch = tasks, epoch
	for _, w := range waiting {
		r.wait(w.awaited, w.task)
	}
	var next []*flight
	for _, f := range going {
		// A stall is the memory of the controller left, which the next does not hold.
		g := &flight{run: f.run, task: f.task, slots: slices.Clone(f.slots), phase: f.phase, cfg: f.cfg,
			life: f.life, reset: f.reset, until: f.until, nudged: make(chan struct{}, 1)}
		if f.held != "" {
			f.cfg.Ledger.move(f.run, func(run *Run) { run.Stalled = false })
			moved()
		}
		r.flying[g.run] = g
		if g.phase == PhaseApply {
			r.flights++
		}
		next = append(next, g)
	}
	r.mu.Unlock()
	r.abandon(abandoned)
	for _, g := range next {
		r.mu.Lock()
		g.follow(r.c.Machine.View())
		done := r.step(g)
		r.mu.Unlock()
		if !done {
			r.goWatch(g)
		}
	}
}

// Tasks are a copy of the Tasks held.
func (r *Runner) Tasks() []Task {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.tasks)
}

// FinishedTask makes the Task of the update run, which began at start on the node's clock and ends now, and holds it.
func (r *Runner) FinishedTask(run int, exception bool, messages []string, start time.Time) Task {
	r.mu.Lock()
	defer r.mu.Unlock()
	t := Task{ID: r.cfg.Ledger.task(r.c.ID), Percent: 100, Exception: exception, Messages: slices.Clone(messages),
		Start: r.c.Tell(start), End: r.c.Tell(r.c.Clock.Now())}
	return r.add(run, t)
}

// current is the Task as the controller holds it now, or t where it holds none.
func (r *Runner) current(t Task) Task {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.held(t)
}

// held is current with r.mu held.
func (r *Runner) held(t Task) Task {
	if i := slices.IndexFunc(r.tasks, func(x Task) bool { return x.ID == t.ID }); i >= 0 {
		return r.tasks[i]
	}
	return t
}

// add holds t, the Task of run, with its request, as it gives it, and drops the oldest Task that has ended, or the oldest, past
// the most held.
func (r *Runner) add(run int, t Task) Task {
	t.Payload = r.asked[run]
	delete(r.asked, run)
	r.tasks = append(r.tasks, t)
	if len(r.tasks) > maxTasks {
		i := slices.IndexFunc(r.tasks, func(t Task) bool { return !t.Running })
		r.tasks = slices.Delete(r.tasks, max(i, 0), max(i, 0)+1)
	}
	return t
}

// edit changes Task id where the controller holds it and it runs: one that ended before its update did stays as it is. r.mu is
// held.
func (r *Runner) edit(id int, set func(*Task)) {
	if i := slices.IndexFunc(r.tasks, func(t Task) bool { return t.ID == id && t.Running }); i >= 0 {
		set(&r.tasks[i])
	}
}

// stalled says whether a stall holds an update of the controller, which keeps it busy whatever the phase; r.mu is
// held.
func (r *Runner) stalled() bool {
	return slices.ContainsFunc(slices.Collect(maps.Values(r.flying)), func(f *flight) bool { return f.held != "" })
}

// restarting says whether the controller has a reset to make by itself, which would end an update begun before it; r.mu is held.
func (r *Runner) restarting() bool {
	return slices.ContainsFunc(slices.Collect(maps.Values(r.flying)), r.owes)
}

// begin holds the flight f and its Task t; one past its transfer counts among the flights.
func (r *Runner) begin(f *flight, t Task) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hold(f, t)
}

// hold is begin with r.mu held, and gives t as it is held.
func (r *Runner) hold(f *flight, t Task) Task {
	r.flying[f.run], f.life = f, r.epoch
	if f.phase != PhaseTransfer {
		r.flights++
	}
	return r.add(f.run, t)
}

// arm has the flight stopped, with its timer, when a reset or a move ends its verify.
func (r *Runner) arm(f *flight, timer clock.Timer) {
	r.mu.Lock()
	defer r.mu.Unlock()
	f.timer = timer
}

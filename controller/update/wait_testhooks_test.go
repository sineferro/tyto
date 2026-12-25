// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package update

import (
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
)

var (
	keyStaged = statekey.Slot("card", "key", statekey.Pending)
	keyActive = statekey.Slot("card", "key", statekey.Active)
)

func valued(k statekey.Key, text string) machine.Change {
	return machine.Change{Key: k, Value: machine.Value{Text: text, Validity: machine.Valid}}
}

func emptied(k statekey.Key) machine.Change { return machine.Change{Key: k, Gone: true} }

// enrolled is what the last reset that a staged value waits for makes.
var enrolled = []machine.Change{valued(keyActive, "true"), emptied(keyStaged)}

// watched is a machine that tells of each time it is asked for its batches.
type watched struct {
	*machinetest.Machine
	asked chan struct{}
}

func (m watched) Events(after uint64) ([]machine.Batch, <-chan struct{}, bool) {
	m.asked <- struct{}{}
	return m.Machine.Events(after)
}

// waiter is a Runner whose machine has a card with a key staged.
type waiter struct {
	*Runner
	m     watched
	moves chan struct{}
}

func newWaiter(t *testing.T) waiter {
	t.Helper()
	clk := clock.NewDriven(time.Unix(0, 0))
	m := watched{machinetest.New(clk, map[statekey.Key]machine.Value{keyActive: {Text: "false"}, keyStaged: {Text: "true"}}),
		make(chan struct{}, 4096)}
	w := waiter{New(Controller{ID: "bmc", Machine: m, Clock: clk, Tell: shown, Guard: func(f func()) { f() }},
		&Config{Ledger: NewLedger()}), m, make(chan struct{}, 1024)}
	off := OnMove(func() { w.moves <- struct{}{} })
	t.Cleanup(func() {
		m.Stop()
		Unwatched()
		off()
	})
	return w
}

func (w waiter) await(value string) Task {
	return w.Await("card", "key", value, "Enrollment", time.Unix(0, 0))
}

// atOnce publishes each of batches while the Runner looks at none of them.
func (w waiter) atOnce(batches ...[]machine.Change) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, b := range batches {
		w.m.Publish(machine.Command{}, b...)
	}
}

// ends is the state of Task id once it has ended.
func (w waiter) ends(t *testing.T, id int) string {
	t.Helper()
	for {
		if is := w.state(id); is != "running" {
			return is
		}
		within(t, w.moves, "the Task did not end")
	}
}

func (w waiter) state(id int) string {
	for _, t := range w.Tasks() {
		switch {
		case t.ID != id:
		case t.Running:
			return "running"
		case t.Exception:
			return "exception"
		default:
			return "completed"
		}
	}
	return "gone"
}

func within(t *testing.T, c <-chan struct{}, or string) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(10 * time.Second):
		t.Fatal(or)
	}
}

func unwatched() <-chan struct{} {
	c := make(chan struct{})
	go func() {
		Unwatched()
		close(c)
	}()
	return c
}

func TestAwait(t *testing.T) {
	for _, c := range []struct {
		name string
		do   func(w waiter)
		ends string
	}{
		{"the value comes into effect", func(w waiter) { w.atOnce(enrolled) }, "completed"},
		{"it does, and another after it", func(w waiter) {
			w.atOnce(enrolled, []machine.Change{valued(keyActive, "false")})
		}, "completed"},
		{"it is taken away", func(w waiter) { w.atOnce([]machine.Change{emptied(keyStaged)}) }, "exception"},
		{"it is taken away, and staged anew", func(w waiter) {
			w.atOnce([]machine.Change{emptied(keyStaged)}, []machine.Change{valued(keyStaged, "true")})
		}, "exception"},
		{"another is staged in its place", func(w waiter) {
			w.atOnce([]machine.Change{valued(keyStaged, "auto")})
		}, "exception"},
		{"the machine forgets how it came into effect", func(w waiter) {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.m.Publish(machine.Command{}, enrolled...)
			w.m.Forget(w.m.View().Seq())
		}, "completed"},
		{"the machine stops", func(w waiter) { w.m.Stop() }, "exception"},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWaiter(t)
			task := w.await("true")
			w.atOnce([]machine.Change{valued(statekey.Slot("card", "key", statekey.Passed), "1")})
			if !task.Running || task.Name != "Enrollment" || w.state(task.ID) != "running" {
				t.Fatalf("while the value is staged the Task is %+v", task)
			}
			c.do(w)
			if got := w.ends(t, task.ID); got != c.ends {
				t.Errorf("the Task ends as %s, want %s", got, c.ends)
			}
			within(t, unwatched(), "what watched for the Task still does")
		})
	}
	t.Run("a value in effect already, and one that nothing stages, are waited for by none", func(t *testing.T) {
		w := newWaiter(t)
		w.atOnce(enrolled)
		if a, b := w.await("true"), w.await("false"); a.Running || a.Exception || b.Running || !b.Exception {
			t.Errorf("the Tasks are %+v and %+v, want one completed and one in an exception", a, b)
		}
		within(t, unwatched(), "a Task that had ended is watched for")
	})
}

// However often a client asks, one Task waits for one value, and those that ended make room for it and for an update's.
func TestAwaitBound(t *testing.T) {
	w := newWaiter(t)
	w.begin(&flight{run: 1, phase: PhaseTransfer, cfg: w.cfg}, Task{ID: 1000, Running: true})
	first := w.await("true")
	for range 200 {
		if got := w.await("true"); got.ID != first.ID {
			t.Fatalf("a value waited for already is answered with Task %d, want %d", got.ID, first.ID)
		}
	}
	id := first.ID
	for range 200 {
		w.atOnce([]machine.Change{emptied(keyStaged)}, []machine.Change{valued(keyStaged, "true")})
		got := w.await("true")
		if got.ID == id || !got.Running || w.state(id) != "exception" {
			t.Fatalf("a value staged anew is answered with %+v, and Task %d is %s, want another Task and an exception", got, id,
				w.state(id))
		}
		id = got.ID
	}
	if a, b := w.state(1000), w.state(id); a != "running" || b != "running" {
		t.Errorf("the Task of the update is %s and the last that waits is %s, want both running", a, b)
	}
}

// A Task that waits neither holds the controller from an update nor is a run of the ledger.
func TestAwaitBesideUpdate(t *testing.T) {
	w := newWaiter(t)
	id := w.await("true").ID
	run := w.Begin("push", time.Unix(0, 0))
	if _, ok := w.Claim(run); !ok || w.Flashing() {
		t.Error("the controller is busy with a Task that waits")
	}
	w.atOnce(enrolled)
	w.ends(t, id)
	if runs := w.cfg.Ledger.Report().Runs; len(runs) != 1 || runs[0].State != RunRunning {
		t.Errorf("the ledger holds %+v, want the update's run alone, as it was", runs)
	}
	if _, ok := w.Claim(run + 1); ok {
		t.Error("the end of a Task that waited let go of the update's claim")
	}
}

// What ends a life of the controller leaves nothing of a Task that waited, and the next is another.
func TestAwaitReset(t *testing.T) {
	for name, end := range map[string]func(*Runner){"a reset": (*Runner).Reset, "a restore": (*Runner).Discard,
		"a crash": (*Runner).Crash} {
		t.Run(name, func(t *testing.T) {
			w := newWaiter(t)
			was := w.await("true")
			within(t, w.m.asked, "nothing watches for the Task")
			end(w.Runner)
			within(t, unwatched(), "what watched for the Task still does")
			if got := w.Tasks(); len(got) != 0 {
				t.Errorf("the controller holds the Tasks %+v, want none", got)
			}
			if got := w.await("true"); got.ID == was.ID || !got.Running {
				t.Errorf("the value is answered with %+v, want a new Task that runs", got)
			}
		})
	}
}

// The controller that replaces another goes on with a Task that waits, on the machine it is on.
func TestAwaitCarried(t *testing.T) {
	from, to := newWaiter(t), newWaiter(t)
	to.cfg = from.cfg
	id := from.await("true").ID
	within(t, from.m.asked, "nothing watches for the Task")
	to.Carry(from.Runner)
	if again := to.await("true"); again.ID != id || !again.Running {
		t.Errorf("carried over, the value is answered with %+v, want Task %d, running", again, id)
	}
	to.atOnce(enrolled)
	if got := to.ends(t, id); got != "completed" {
		t.Errorf("the Task ends as %s, want completed", got)
	}
	within(t, unwatched(), "the controller left still watches for the Task")

	from, to = newWaiter(t), newWaiter(t)
	id = from.await("true").ID
	from.atOnce(enrolled)
	to.Carry(from.Runner)
	if got := to.state(id); got != "completed" {
		t.Errorf("one that had come into effect is carried over as %s, want completed", got)
	}
}

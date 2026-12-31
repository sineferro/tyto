// SPDX-License-Identifier: BSD-3-Clause

package update

import (
	"context"
	"math"
	"net/url"
	"time"

	"github.com/sineferro/tyto/machine"
)

// Fetch has the update run, asked for at now and claimed in the life epoch of the controller, fetch its image from u after it
// is answered, and gives the Task to answer it with. It reports false, and begins nothing, where a reset ended that life. The
// claim holds the controller until the image has arrived. Whatever takes the update from the controller ends the fetch, and so
// does the end of the machine.
func (r *Runner) Fetch(run, epoch int, u *url.URL, named map[Slot]bool, now time.Time) (Task, bool) {
	ctx, quit := context.WithCancel(context.Background())
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.epoch != epoch {
		quit()
		return Task{}, false
	}
	f, t := r.open(run, now, quit)
	r.untilStopped(ctx, quit)
	done := watching()
	go r.c.Guard(func() {
		defer done()
		defer quit()
		sum, err := r.cfg.Fetch.Get(ctx, u, r.cfg.MaxImage, r.cfg.Sizes())
		taken := false
		if ctx.Err() == nil {
			r.c.Itself(func() { taken = true; r.arrived(f, sum, named, err) })
		}
		if !taken {
			r.miss(f)
		}
	})
	return t, true
}

// untilStopped has quit called once the machine stops, which its node does as it ends, unless ctx ends first.
func (r *Runner) untilStopped(ctx context.Context, quit context.CancelFunc) {
	done := watching()
	more := func() <-chan struct{} {
		_, next, _ := r.c.Machine.Events(math.MaxUint64) // none of what happened is wanted
		return next
	}
	go r.c.Guard(func() {
		defer done()
		defer quit()
		for next := more(); next != nil; next = more() {
			select {
			case <-next:
			case <-ctx.Done():
				return
			}
		}
	})
}

// arrived goes on with f once its fetch has ended, in the controller's turn at writes: with the image of digest sum, or with
// err. Its Task is made already, so what refuses the image, or by now any update, ends that one, in the transfer.
func (r *Runner) arrived(f *flight, sum Digest, named map[Slot]bool, err error) {
	messages, stopped := r.c.Stops()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.flying[f.run] != f {
		return
	}
	if err != nil {
		end, stated := r.cfg.Refusals[r.cfg.FetchFailed]
		if !stated {
			end.Task = &TransferFailed
		}
		r.refuse(f, end)
		return
	}
	if stopped {
		r.refuse(f, Refusal{Task: &TaskEnd{Phase: PhaseTransfer, Messages: messages}})
		return
	}
	j := r.Judge(sum, named)
	f.by = j.By
	f.cfg.Ledger.move(f.run, func(run *Run) { run.SHA256 = j.SHA256 })
	switch {
	case j.By != "":
		r.refuse(f, r.cfg.Refusals[j.Refusal])
	case r.cfg.Phases != nil && len(j.Writes) > 0:
		r.landed(f, j)
		r.letGo(f.run)
		moved()
	default:
		res := r.deliver(j.Writes)
		if res.Outcome != machine.Applied {
			if id := r.c.Refusal(res); id != "" {
				r.edit(f.task, func(t *Task) { t.Messages = append(t.Messages, id) })
			}
			r.finish(f, RunRefused, PhaseApply, nil)
			return
		}
		if r.cfg.Installs.by(j.Writes) {
			r.installing(f, j)
			r.letGo(f.run)
			return
		}
		f.cfg.Ledger.move(f.run, func(run *Run) { run.Sets, run.Unmapped = versions(j.Writes), !j.Named })
		r.finish(f, RunCompleted, PhaseDone, nil)
	}
}

// refuse ends f in its transfer, its Task in an exception with the messages of end, which has none where it is an answer. r.mu
// is held.
func (r *Runner) refuse(f *flight, end Refusal) {
	if end.Task != nil {
		r.edit(f.task, func(t *Task) { t.Messages = append(t.Messages, end.Task.Messages...) })
	}
	r.finish(f, RunRefused, PhaseTransfer, nil)
}

// miss ends f, whose image came to a controller that is down or whose machine has stopped, where nothing else has.
func (r *Runner) miss(f *flight) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.flying[f.run] == f {
		r.finish(f, RunAbandoned, PhaseTransfer, nil)
	}
}

// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/belief"
	"github.com/sineferro/tyto/machine"
	surf "github.com/sineferro/tyto/view/life"
)

// relay is the exposing controller's way to a relayed controller: it relays the requests the controller owns, on the
// truth beneath the exposing controller's view of the machine, so both show one instant; a relayed controller that
// desyncs answers on its own view, read as it answers, which holds what it believes. The owner's head, ETag and bytes
// pass through as the capture holds them; only the Date is the relay's, skew behind. A relay is open while the host it
// waits on is at its boot complete, or always where it waits on none. Where it is supervised, a panic in the relayed
// controller is its crash alone, never the node's: it is listed among the failures, its reports stop, and its paths
// answer as down until the operator resets it.
//
// A relayed write skips the owner's writer turn, down check and gate. Where a turn is ever taken for it, the exposing
// controller's comes before the owner's, never the reverse.
type relay struct {
	n        *Node
	id       answerer.ID
	bmc      *controller.Sim // answers for the relayed controller while it is down
	rep      *controller.Reports
	skew     time.Duration
	host     string // the computer whose boot complete opens the relay; "" for a relay always open
	ready    string
	notReady []byte // the body the exposing controller answers the relay's paths with while it is shut
	queries  profile.Queries
	rebuild  func() (*controller.Sim, error) // nil for a relay that is not supervised
	view     func(snap machine.Instant) machine.Instant
	load     *surf.Surface // the load ladder the relayed controller climbs, nil for none

	mu   sync.Mutex
	rc   *controller.Sim
	down bool
}

func (r *relay) current() (*controller.Sim, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.rc, r.down
}

func (r *relay) Owner() *controller.Sim {
	rc, _ := r.current()
	return rc
}

// Open says whether the relay is open as of the truth beneath snap, whatever the exposing controller believes. The
// owner's own state is no part of it: an expand inlines a relayed member in its own form while the owner boots, and only
// a request that reaches the owner finds it down.
func (r *relay) Open(snap machine.Instant) bool {
	_, down := r.current()
	return !down && (r.host == "" || machine.BootComplete(belief.Truth(snap), r.host, r.ready))
}

func (r *relay) NotReady() []byte { return r.notReady }

func (r *relay) Queries() profile.Queries { return r.queries }

// Relay relays req to the relayed controller, which answers through the BMC's not-ready form while it is down or
// booting: one that answers nothing leaves the BMC answering, never dropping the connection itself. A relayed controller
// with a load ladder counts each request it is relayed, and answers through the BMC's not-ready form in any state its
// load reached but slow, whose delay the node waited out before the BMC took the request.
func (r *relay) Relay(ctx context.Context, req *controller.Request, view controller.View) controller.Answer {
	ask := func(rc *controller.Sim) controller.Answer { return rc.Answer(ctx, req, r.viewOf(req, view)) }
	if r.load == nil {
		return r.guard(req.Path, view, ask)
	}
	if st := r.load.Status(); st.State != surf.Up && st.State != surf.Slow {
		r.load.Answered(true)
		return r.bmc.Shut(req.Path, view.Machine)
	}
	a := r.guard(req.Path, view, ask)
	if !a.Standin && !a.Unanswered {
		r.load.Answered(a.Status != http.StatusNotFound)
	}
	return a
}

// viewOf is the view the relayed controller answers req on, given the exposing controller's: as of a stale surface's copy
// where req reads from one, else as r.view makes it.
func (r *relay) viewOf(req *controller.Request, view controller.View) controller.View {
	if f := req.Frozen(); f != nil {
		return r.frozenView(f)
	}
	return view.With(r.view(view.Machine))
}

// frozenView is the view the relayed controller shows from the copy f: its own as f holds it where it keeps a view of its
// own, else as r.view makes it of the exposing controller's view in f.
func (r *relay) frozenView(f *controller.Frozen) controller.View {
	if v, ok := f.Relayed[string(r.id)]; ok {
		return v
	}
	return f.Own.With(r.view(f.Own.Machine))
}

// Failure is the owner's error at status for path, dated as Relay dates the owner's answers.
func (r *relay) Failure(path string, status int, view controller.View) controller.Answer {
	return r.guard(path, view, func(rc *controller.Sim) controller.Answer { return rc.Failure(path, status) })
}

// guard runs ask against the current relayed controller and dates its answer. The BMC answers its not-ready form instead
// when the controller is down, panics or answers nothing.
func (r *relay) guard(path string, view controller.View, ask func(*controller.Sim) controller.Answer) (a controller.Answer) {
	rc, down := r.current()
	dated := func() controller.Answer {
		a := ask(rc)
		a.Header = controller.Dated(a.Header, r.bmc.Time(view).Add(-r.skew))
		return a
	}
	if r.rebuild == nil {
		return dated()
	}
	if down || rc.Down() {
		return r.bmc.Shut(path, view.Machine)
	}
	defer caught(func() { r.crashed(rc); a = r.bmc.Shut(path, view.Machine) })
	crashPoint(r.n.index, string(r.id))
	if a = dated(); a.Unanswered {
		return r.bmc.Shut(path, view.Machine)
	}
	return a
}

// halt takes the relayed controller down, its reports halted and what follows the machine for it stopped, as its panic
// did in the life the node left for another level.
func (r *relay) halt() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.down = true
	r.rep.Halt()
	r.rc.Stop()
}

// rehalt halts the reports of a relayed controller that went down during its reset, which resumed them.
func (r *relay) rehalt() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.down {
		r.rep.Halt()
	}
}

// crashed lists a panic in the relayed controller rc, and takes it down once, stopping its reports and ending its
// updates. A late panic of one the operator has since replaced is listed and touches the one now serving not at all.
func (r *relay) crashed(rc *controller.Sim) {
	r.mu.Lock()
	current := r.rc == rc
	taken := current && !r.down
	if taken {
		// Halted before the panic is listed and under the lock revive takes, so a reset prompted by the listing revives
		// after the halt and its boot's pause replaces it.
		r.rep.Halt()
		rc.Stop()
	}
	r.down = r.down || current
	r.mu.Unlock()
	if taken {
		// A stall-clear would otherwise wake an update the dead controller still held. Outside the lock, which a reset
		// waits on, as ending them reaches the ledger and the machine.
		r.n.end(string(r.id), rc)
	}
	marker := r.n.failed(string(r.id))
	crashPoint(r.n.index, "listed")
	if !current {
		r.n.log("%s: a panic in a relayed controller since replaced; the one serving carries on", marker)
		return
	}
	r.n.log("%s: a panic in its relayed controller; it is down until it is reset", marker)
}

// revive brings a down relayed controller back as after its reset, or its reset to factory where factory: composed again and
// booting, with the durable state the old one held where it can be taken and the reset keeps it, its reports refreshing
// from the first due once it has booted, following the machine until ctx ends. The writes the old one listed as unmodelled stay
// listed.
func (r *relay) revive(ctx context.Context, factory bool) error {
	rc, err := r.rebuild()
	if err != nil {
		return err
	}
	old := r.Owner()
	h, ok := r.n.leave(string(r.id), old, true)
	r.n.end(string(r.id), old) // what it carried over from another level since its panic is no one's after its reset
	old.Stop()                 // a follower begun for it while it was down would otherwise run beside the new one's
	if ok {
		if r.n.salvage(string(r.id), rc, h.kept) != nil {
			r.n.log("%s: its state could not be given back after its reset; it starts as composed", r.id)
		}
		r.n.carry(h.unmodelled, h.unlisted, h.dropped) // its log goes with it
	}
	rc.Follow(ctx)
	logHooks(r.n.modelNow().m, r.id, rc)
	r.mu.Lock()
	r.rc, r.down = rc, false
	r.mu.Unlock()
	reset(rc, factory)
	return nil
}

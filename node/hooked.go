// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"cmp"
	"context"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/view/https"
	surf "github.com/sineferro/tyto/view/life"
)

// hooked is a life's controller, entered through the life's door and the node's fault hook: a request it answers, or a
// fault answers in its place, waits at the door while the node moves to another level.
type hooked struct {
	*controller.Sim
	index int
	door  *barrier
	// now is the controller the node serves now, which takes what a fault records once the node has moved.
	now func() *controller.Sim
	// surface is the life of the Redfish service, nil for none: a read it meets while stale is answered from its copy,
	// and a request it meets while loaded answers as its ladder says.
	surface *surf.Surface
	// loads is the load ladder of the relayed controller that owns a path, nil for none.
	loads func(path string) *surf.Surface
	clk   clock.Clock
}

// The listener finds these by type assertion, so a renamed method would turn its part off without a word.
var (
	_ https.Faultable = hooked{}
	_ https.Streamer  = hooked{}
	_ https.Delayer   = hooked{}
	_ https.Certified = hooked{}
	_ https.Shared    = (*door)(nil)
)

// stale is the copy the surface answers from while it is stale, and nil while it is not.
func (h hooked) stale() *controller.Frozen {
	if cp, stale := h.surface.Copy(); stale {
		f, _ := cp.(*controller.Frozen)
		return f
	}
	return nil
}

// Delay is the delay of the slow relayed controller r goes to, which the listener waits out before the BMC takes
// anything for r, as it does a slow surface's, so that the wait holds nothing of either controller's and the answer is
// made, and dated, once it is over. A request the BMC answers itself, one it refuses for its credentials among them,
// waits nothing of the relayed controller's.
func (h hooked) Delay(r *controller.Request) (time.Duration, clock.Clock) {
	if ow := h.loads(r.Path); ow != nil {
		if st := ow.Status(); st.State == surf.Slow && h.Relays(r) {
			return st.Step.Delay, h.clk
		}
	}
	return 0, nil
}

// Do answers r, whose delays the listener has waited out.
func (h hooked) Do(ctx context.Context, r *controller.Request) controller.Answer {
	if h.surface == nil {
		return h.do(ctx, r)
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		r.Stale = h.stale
	}
	if st := h.surface.Status(); st.State == surf.Refusing {
		return h.refuse(ctx, r, st.Step)
	}
	a := h.do(ctx, r)
	if !a.Unanswered {
		h.surface.Answered(a.Status != http.StatusNotFound)
	}
	return a
}

// refuse is the refusal of r while the surface's ladder is on the refusing step st, through the door and logged as
// answered in the controller's place, which counts on the ladder. A controller that is down answers as it does while
// down: a ladder state that outlives its reboot answers nothing for it.
func (h hooked) refuse(ctx context.Context, r *controller.Request, st *platform.LadderStep) controller.Answer {
	return h.answered(nil, func() {}, func() controller.Answer {
		if h.Down() {
			return h.Sim.Do(ctx, r)
		}
		a := refusal(h.Sim, st)
		h.Sim.Taken(r, a.Status)
		h.surface.Answered(true)
		return a
	})
}

// refusal is c's refusal of a request while its ladder is on the refusing step st.
func refusal(c *controller.Sim, st *platform.LadderStep) controller.Answer {
	a := c.Unavailable(cmp.Or(st.Status, http.StatusServiceUnavailable))
	if st.RetryAfter > 0 {
		a.Header = append(a.Header, wire.Header{Name: "Retry-After", Value: strconv.Itoa(int(st.RetryAfter / time.Second))})
	}
	return a
}

// do is Do through the door.
func (h hooked) do(ctx context.Context, r *controller.Request) controller.Answer {
	abort, done := r.Abort, func() {}
	if abort != nil {
		// A request that streams its body may go on to fetch, which a move must end as it ends the body.
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		abort, done = func() { r.Abort(); cancel() }, cancel
	}
	return h.answered(abort, done, func() controller.Answer { return h.Sim.Do(ctx, r) })
}

// answered is the answer of a request that passes the door, or none where the node has moved: abort is as enter takes
// it, and left is called once the request has left or was refused. A move that waits for the answer to be written
// hurries it.
func (h hooked) answered(abort, left func(), answer func() controller.Answer) controller.Answer {
	id, ok := h.door.pass(abort)
	if !ok {
		left()
		return controller.Answer{Unanswered: true}
	}
	a := h.through(func() { left(); h.door.leave(id) }, func() controller.Answer {
		crashPoint(h.index, "redfish")
		return answer()
	})
	if a.Feed == nil {
		a.Waited = func(hurry func()) { h.door.waited(id, hurry) }
	}
	return a
}

func (h hooked) Failure(path string, status int) controller.Answer {
	return h.answered(nil, func() {}, func() controller.Answer { return h.Sim.Failure(path, status) })
}

// Taken records r as a fault took it in the controller's place, in the log of the level the node is at.
func (h hooked) Taken(r *controller.Request, status int) {
	h.recorded(func(s *controller.Sim) { s.Taken(r, status) })
}

// Expire ends the session r presents at the level the node is at.
func (h hooked) Expire(r *controller.Request) { h.recorded(func(s *controller.Sim) { s.Expire(r) }) }

func (h hooked) recorded(f func(*controller.Sim)) {
	if !h.door.record() {
		f(h.now())
		return
	}
	defer h.door.leave(0)
	f(h.Sim)
}

// through is the answer of a request let in at the door, which leaves it once the answer is done with, as the listener
// says once it has written it: a move must not end the life while one of its answers is still on its way out. One that
// panics never leaves: the crash it causes opens the door, once the life is marked crashed.
func (h hooked) through(leave func(), answer func() controller.Answer) controller.Answer {
	leave = sync.OnceFunc(leave)
	a := answer()
	if a.Feed != nil {
		// A stream never ends of itself, so it holds no move back: the end of its life ends it.
		leave()
	}
	done := a.Done
	a.Done = func() {
		if done != nil {
			done()
		}
		crashPoint(h.index, "sent")
		leave()
	}
	return a
}

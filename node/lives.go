// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/sineferro/libhootl/clock"
	panics "github.com/sineferro/libhootl/process/caught"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/view/https"
	surf "github.com/sineferro/tyto/view/life"
)

// life is one run of a node's controllers, from its start or its last restart to its end, which ends its context.
type life struct {
	ctl     *controller.Sim
	relays  map[answerer.ID]*relay          // a modelled node's way to each relayed controller it serves
	surface *surf.Surface                   // the life of the Redfish service the BMC serves, nil where its set states none
	ipmi    *ipmiLife                       // the IPMI over LAN it serves, nil for none
	codes   map[string]string               // the code that the host's POST gives at each of its states, nil for none
	loads   func(path string) *surf.Surface // the load ladder of the relayed controller that owns a path, nil for none
	// pending are the controllers whose load drew a recovery, at most once each, which the life's recoveries restart;
	// recovering is signalled as one is added.
	pmu        sync.Mutex
	pending    map[answerer.ID]bool
	recovering chan struct{}
	number     int // 0 for the first
	ctx        context.Context
	end        context.CancelFunc
	crashed    bool
	left       bool          // the node moved to another level, which made the life that serves it next
	serving    bool          // the node's accept loop took the life to serve
	stopped    chan struct{} // closed when the life has stopped serving
	door       *barrier      // every request of the life passes it
}

// newLife is a life of node index with no controllers yet. What its controllers do before it begins may crash it.
func newLife(index int) *life {
	l := &life{relays: map[answerer.ID]*relay{}, pending: map[answerer.ID]bool{}, recovering: make(chan struct{}, 1),
		stopped: make(chan struct{}), door: &barrier{index: index}}
	l.ctx, l.end = context.WithCancel(context.Background())
	return l
}

func (l *life) begin(number int) *life {
	l.number = number
	for _, sim := range l.controllers() {
		sim.Follow(l.ctx)
	}
	return l
}

// errRestart is a node that could not start its next life: it serves no more, and the others carry on.
var errRestart = errors.New("node: a node could not restart")

// maxFailures bounds the failures a node lists; the log names every crash.
const maxFailures = 64

// Serve serves until ctx ends, then closes every listener.
func (n *Node) Serve(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer n.closeHost() // after the machine has stopped, and with no lock held
	defer n.bmc.Close()
	defer n.closeHMC()
	if n.model != nil {
		defer n.stop()
	}
	defer n.sched.stop()
	gates := n.newGates()
	n.mu.Lock()
	n.gates = gates
	n.mu.Unlock()
	n.opmu.Lock()
	n.bmc.Begin()
	if n.behind != nil {
		n.behind.Begin()
	}
	n.opmu.Unlock()
	n.suitNow() // the port of a level that serves no IPMI refuses from the start
	crashPoint(n.index, "sockets-made")
	var (
		wg       sync.WaitGroup
		adminErr error
	)
	wg.Go(func() {
		defer cancel()
		adminErr = n.serveAdmin(ctx)
	})
	if n.levels {
		n.mu.Lock()
		n.served = ctx
		n.mu.Unlock()
		wg.Go(func() { n.watch(ctx) })
	}
	rfErr := n.lives(ctx, gates)
	cancel()
	for _, g := range gates {
		g.close()
	}
	wg.Wait()
	return errors.Join(rfErr, adminErr)
}

// newGates are the gates of the node's own sockets, made before the operator can act so that an act that changes a surface
// finds the socket to wait for: the Redfish one first.
func (n *Node) newGates() []*gate {
	redfish, ipmiOf := n.bmc.surfaces()
	g := newGate(n.redfish, n.index, redfish, func() {
		n.log("%s: the Redfish port could not be listened on again", n.failedAs(operator.KindListen, "redfish"))
	}, func() {
		n.log("the Redfish port could not be kept: a crashed surface takes each connection and resets it")
	})
	gates := []*gate{g}
	if n.ipmi != nil {
		gates = append(gates, packetGate(n.ipmi, n.index, ipmiOf, func() {
			n.log("%s: the IPMI port could not be listened on again", n.failedAs(operator.KindListen, ipmiSurface))
		}, func() {
			n.log("the IPMI port could not be kept: a crashed surface drops each datagram")
		}))
	}
	return gates
}

// stop stops the node's machine once no act of the operator is under way: a level under way makes the machine stopped.
func (n *Node) stop() {
	crashPoint(n.index, "shutdown")
	n.opmu.Lock()
	defer n.opmu.Unlock()
	n.model.m.Stop()
}

// lives serves one life after another, each ended by a crash, until ctx ends, the listener fails or a life cannot
// start. A run of lives that each end within a second waits a little more before each next, on wall time, as the
// socket guard does: the node clock may stand still.
func (n *Node) lives(ctx context.Context, gates []*gate) error {
	wall := livesClock()
	for quick := 0; ; {
		n.mu.Lock()
		l, lim := n.life, n.limits
		l.serving = true
		n.mu.Unlock()
		lctx, cancel := context.WithCancel(l.ctx)
		stop := context.AfterFunc(ctx, cancel)
		started := wall.Now()
		err := n.serveLife(lctx, gates, l, lim)
		stop()
		cancel()
		crashPoint(n.index, "stopped")
		close(l.stopped)
		n.mu.Lock()
		crashed, left := l.crashed, l.left
		n.mu.Unlock()
		switch {
		case ctx.Err() != nil:
			return nil
		case left:
			quick = 0
			continue
		case !crashed:
			return err
		}
		quick++
		if wall.Now().Sub(started) >= time.Second {
			quick = 0
		}
		if !pause(ctx, wall, restartPause(quick)) {
			return nil
		}
		if err := n.relive(); err != nil {
			return err
		}
	}
}

// restartPause is the wait before a node's next life once quick lives in a row have each ended within a second.
func restartPause(quick int) time.Duration {
	if quick <= 8 {
		return 0
	}
	return min(5*time.Millisecond<<min(quick-9, 8), 100*time.Millisecond)
}

func pause(ctx context.Context, clk clock.Clock, d time.Duration) bool {
	return d <= 0 || clock.Wait(ctx, clk, d) == nil
}

// serveLife serves the BMC of l on gates, the Redfish one first, until ctx ends or a socket is lost; a panic in its accept
// loop is l's crash.
func (n *Node) serveLife(ctx context.Context, gates []*gate, l *life, lim https.Limits) (err error) {
	defer caught(func() { n.crash(l, "accept"); err = nil })
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer func() {
		cancel()
		wg.Wait()
	}()
	wg.Go(func() { n.recoveries(ctx, l) })
	return n.bmc.serve(ctx, l, gates, lim)
}

// caught has told tell of a panic in the function that defers it, which ends there. Each unit of the node defers it at its
// boundary.
func caught(tell func()) {
	if r := recover(); r != nil {
		panics.Panic(r)
		tell()
	}
}

// guard runs what l runs of itself, off any request: a panic in it is l's crash in unit.
func (n *Node) guard(l *life, unit string) func(func()) {
	return func(f func()) {
		defer caught(func() { n.crash(l, unit) })
		f()
	}
}

// crashNow is the crash, in a unit of the node's own, of the life it is in.
func (n *Node) crashNow(unit string) { n.crash(n.lifeNow(), unit) }

// crash lists a panic in unit during l, writes its crash marker to the log, and ends l.
func (n *Node) crash(l *life, unit string) {
	marker := n.failed(unit)
	n.mu.Lock()
	l.crashed = true
	n.mu.Unlock()
	// Ended before a move waiting at the door is let go, so that a connection made once the move is refused is never
	// taken by the life that crashed.
	l.end()
	crashPoint(n.index, "ended")
	l.door.fail()
	if n.modelNow() != nil {
		n.log("%s: a panic in its %s; restarting its controllers, as after their reset, with what they keep across one: "+
			"the machine carries on", marker, unit)
		return
	}
	n.log("%s: a panic in its %s; restarting as after an AC restore", marker, unit)
}

// failed lists a panic in unit, and gives its marker.
func (n *Node) failed(unit string) string { return n.failedAs(operator.KindPanic, unit) }

// failedAs lists a failure of kind in unit, and gives its marker, which names a panic a crash.
func (n *Node) failedAs(kind, unit string) string {
	defer n.news.ring() // once the lock is free
	n.mu.Lock()
	defer n.mu.Unlock()
	n.crashes++
	word := "crash-"
	if kind != operator.KindPanic {
		word = kind + "-"
	}
	marker := word + strconv.Itoa(n.crashes)
	if len(n.failures) < maxFailures {
		n.failures = append(n.failures, operator.Failure{Kind: kind, Unit: unit, Marker: marker, At: n.clk.Now()})
	}
	return marker
}

// relive starts the node's next life: its controllers composed again from the capture, as after their reset, each
// taking the durable state the one it replaces held. A panic composing them is listed, and the node stops.
func (n *Node) relive() (err error) {
	defer caught(func() {
		n.log("%s: a panic in its restart; it serves no more", n.failed("restart"))
		err = errRestart
	})
	crashPoint(n.index, "restart")
	n.opmu.Lock()
	defer n.opmu.Unlock()
	n.mu.Lock()
	was, carried, over, dropped, ipmiDropped := n.life, slices.Clone(n.carried), n.unlisted, n.dropped, n.ipmiDropped
	n.mu.Unlock()
	number := was.number + 1
	kept := map[string]controller.Durable{}
	olds := was.controllers()
	for _, id := range slices.Sorted(maps.Keys(olds)) {
		h, ok := n.leave(id, olds[id], n.model != nil)
		// Even where leave panicked: an update the dead controller still held could be woken by a later stall-clear.
		n.end(id, olds[id])
		if !ok {
			continue
		}
		carried, over = folded(carried, over, h.unmodelled, h.unlisted)
		dropped += h.dropped // the new life's controllers start with empty logs
		ipmiDropped += h.ipmiDropped
		if n.model != nil {
			kept[id] = h.kept
		}
	}
	l, _, err := n.compose(n.res, n.tree, n.model, number)
	if err != nil {
		return errors.Join(errRestart, err)
	}
	for id, sim := range l.controllers() {
		d, ok := kept[id]
		if !ok {
			continue
		}
		// A panic may leave the state torn, and a restart that stopped on it would turn a crash into the node's end.
		err := keptFault()
		if err == nil {
			err = n.salvage(id, sim, d)
		}
		if err != nil {
			n.log("%s: its state could not be given back after the restart; it starts as composed", id)
		}
	}
	defer n.news.ring() // once the lock is free
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.timeout > 0 {
		if err := l.ctl.SetTimeout(n.timeout); err != nil {
			return errors.Join(errRestart, err)
		}
	}
	n.life.stopSurfaces()
	n.life, n.carried, n.unlisted = l.begin(number), carried, over
	n.dropped, n.ipmiDropped = dropped, ipmiDropped
	n.restarted()
	for _, g := range n.gates {
		g.poke()
	}
	return nil
}

// salvage gives sim the state d that the controller id it replaces held, and names in the log each place whose value sim could
// not hold, never the value.
func (n *Node) salvage(id string, sim *controller.Sim, d controller.Durable) error {
	left, err := sim.Salvage(d)
	if err != nil {
		return err
	}
	for _, at := range left {
		n.log("%s: the value it held at %s#%s is not one it can hold, and is left out", id, at.Path, at.Pointer)
	}
	return nil
}

// handed is what a controller being replaced hands on: its durable state, the unmodelled writes it listed and how many
// found no room, and how many entries of each request log go with it, given way or held.
type handed struct {
	kept                 controller.Durable
	unmodelled           []controller.UnmodelledWrite
	unlisted             int
	dropped, ipmiDropped int
}

// leave is what sim, the controller id being replaced, hands on, its durable state only where durable is set; or false
// where taking it panicked, which is listed. A controller whose life crashed may be torn, and a replacement that starts
// as composed, its writes and log entries lost, is no reason to end the node.
func (n *Node) leave(id string, sim *controller.Sim, durable bool) (h handed, ok bool) {
	defer caught(func() {
		n.log("%s: a panic taking the state of %s; it starts as composed", n.failed(id), id)
		h, ok = handed{}, false
	})
	if durable {
		crashPoint(n.index, "keeping")
		h.kept = sim.Save()
	}
	crashPoint(n.index, "handing")
	h.unmodelled, h.unlisted, h.dropped = sim.Unmodelled(), sim.Unlisted(), sim.Dropped()+len(sim.Log())
	h.ipmiDropped = sim.IPMI().Dropped() + len(sim.IPMI().Log())
	return h, true
}

// end ends the updates sim, the controller id being replaced, held, as its reset does; a panic doing so is listed, and
// the restart goes on, as one taking a torn controller's state does.
func (n *Node) end(id string, sim *controller.Sim) {
	defer caught(func() { n.log("%s: a panic ending the updates of %s", n.failed(id), id) })
	crashPoint(n.index, "ending")
	sim.Crashed()
}

// lifeNow is the life the node serves now.
func (n *Node) lifeNow() *life {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.life
}

func (n *Node) current() *controller.Sim { return n.lifeNow().ctl }

// setTimeout overrides the session timeout of this life and of every one after it.
func (n *Node) setTimeout(d time.Duration) error {
	n.opmu.Lock()
	defer n.opmu.Unlock()
	n.mu.Lock()
	defer n.mu.Unlock()
	if err := n.life.ctl.SetTimeout(d); err != nil {
		return err
	}
	n.timeout = d
	return nil
}

// guarded is h with a panic in it recovered as the node's crash, and the request it was serving aborted.
func (n *Node) guarded(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer caught(func() { n.crashNow("admin"); panic(http.ErrAbortHandler) })
		crashPoint(n.index, "admin")
		h.ServeHTTP(w, r)
	})
}

// hold holds each controller of the life down, the BMC only where bmc is set, but a relayed one down after a panic, and
// gives what releases them, booting them where by names the act that the reboot is by. A relayed controller that panics
// while held stays down, its reports halted, until the operator resets it.
func (l *life) hold(bmc bool) func(by string) {
	var releases []func(string)
	for id := range l.controllers() {
		if bmc || id != string(answerer.BMC) {
			releases = append(releases, l.holdOne(id))
		}
	}
	return func(by string) {
		for _, release := range releases {
			release(by)
		}
	}
}

// holdOne is hold of the one controller id.
func (l *life) holdOne(id string) func(by string) {
	r, relayed := l.relays[answerer.ID(id)]
	if !relayed {
		return l.ctl.Hold()
	}
	sim, down := r.current()
	if down {
		return func(string) {}
	}
	release := sim.Hold()
	return func(by string) {
		release(by)
		r.rehalt()
	}
}

func (l *life) controllers() map[string]*controller.Sim {
	out := map[string]*controller.Sim{string(answerer.BMC): l.ctl}
	for id, r := range l.relays {
		out[string(id)] = r.Owner()
	}
	return out
}

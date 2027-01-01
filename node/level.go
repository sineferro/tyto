// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"

	"github.com/sineferro/roost/start/admission"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/belief"
	"github.com/sineferro/tyto/ingest/placement"
	"github.com/sineferro/tyto/ingest/recorded"
	"github.com/sineferro/tyto/node/blueprint"
	"github.com/sineferro/tyto/nodeapi/bodies"
	"github.com/sineferro/tyto/operator"
)

// level moves a modelled node to the bundle of its platform tree that Config.Level resolves, so that the node is at
// that bundle when it returns, or changes nothing; a move to the bundle it is at is none. The move is one step to the
// node's clients: the requests under way end before the state is taken, and those that come meanwhile wait for the
// move, refused at their connection once it is made and answered at the old level where it fails.
//
// The machine's state, and each controller's durable state, boot, request log and what it holds out of step with the
// machine, are kept as far as the new level holds them: a controller it does not serve is dark, its state held aside
// for a level that serves it again. The active slots of the firmware the bundle states hold the versions it states, and
// the node takes them, as it takes the slots a self-levelling finds.
// The sessions and the pins are lost, and an account made with a name that the new level has no path for. The listeners,
// certificate, clock, identity, accounts, protocol faults, session timeout override, run validity's failures and unmodelled
// writes carry on, as across a restart.
//
// A bundle the tree lacks, or one the roost cannot serve, is a refusal of the request; a bundle the tree's firmware
// steps do not let follow the one the node is at, and a level that cannot hold the node's state, are conflicts, and any
// other failure the node's.
func (n *Node) level(bundle string) error {
	n.turn.take()
	defer n.turn.end()
	n.mu.Lock()
	at, pl := n.res.Bundle(), n.res.Platform()
	n.mu.Unlock()
	if bundle == at {
		return nil
	}
	res, err := n.cfg.Level(bundle)
	switch {
	case err != nil:
	case !pl.Steps.Follows(at, bundle):
		return operator.Conflict("bundle-not-followed", errNotFollowed)
	default:
		if err = n.moveTo(res, true); err == nil {
			n.placed()
		}
	}
	var refused *admission.Refusal
	switch {
	case err == nil:
		return nil
	case errors.Is(err, admission.ErrNoBundle):
		return operator.Invalid("no-bundle", err)
	case errors.As(err, &refused):
		return operator.Invalid("bundle-refused", err)
	case errors.Is(err, errSnapshot):
		return operator.Conflict("bundle-snapshot", err)
	}
	return errors.Join(operator.ErrUnavailable, err)
}

// errNotFollowed is a move the platform's firmware steps do not take from the bundle the node is at.
var errNotFollowed = errors.New("node: the platform's firmware steps do not take the node to that bundle from here")

// errCrashed is a move or a restore whose life crashed, or was restarted after a crash, while it waited for its
// requests.
var errCrashed = errors.New("node: the controllers crashed while it waited for the requests under way")

// errShutdown is a move or a restore the end of the node overtook while it waited for its requests.
var errShutdown = errors.New("node: the node was shut down while it waited for the requests under way")

// moveTo makes the node's next life of the start res, carrying the state of this one across. Nothing of the node
// changes until every step that can fail has passed. The requests under way end without the operator's acts held off,
// since one may wait on node time that only the operator moves; the state is taken and handed over with them held off.
//
// Where stated, the active slots of the firmware the new bundle states hold the versions it states, as an operator's move
// leaves them; a move the slots made finds them so already.
func (n *Node) moveTo(res *admission.Resolved, stated bool) error {
	to, err := n.composed(res)
	if err != nil {
		return err
	}
	return n.enter(to, stated, nil)
}

// next is a level the node could move to: its next life there, over a machine that has yet to take a state. It is entered
// or dropped.
type next struct {
	res    *admission.Resolved
	tree   *recorded.Tree
	places *placement.Placement
	mo     *model
	old, l *life
	made   *blueprint.Composition
	served bodies.Captured
}

// drop ends a level that is not entered.
func (to *next) drop() { to.mo.m.Stop() }

// composed is the node's next life of the start res. Nothing of the node changes. It requires the turn held.
func (n *Node) composed(res *admission.Resolved) (*next, error) {
	own, tree, places, err := treesOf(res, n.cfg)
	if err != nil {
		return nil, err
	}
	bp, err := blueprint.Of(res, own, writeClasses())
	if err != nil {
		return nil, err
	}
	tree = tagged(n.cfg, bp, tree)
	mo, err := n.modelOf(bp, res, tree)
	if err != nil {
		return nil, err
	}
	to := &next{res: res, tree: tree, places: places, mo: mo, old: n.lifeNow()}
	if to.l, to.made, err = n.compose(res, tree, mo, to.old.number+1); err == nil {
		to.served, err = n.capturedOf(res)
	}
	if err != nil {
		to.drop()
		return nil, err
	}
	return to, nil
}

// enter makes the level to the node's, as moveTo does. It carries the state of the old level across, or, where saved is given,
// makes that snapshot of the new level the node's state, as restoreIn does, before a request reaches it.
func (n *Node) enter(to *next, stated bool, saved []byte) error {
	old, l, mo, number := to.old, to.l, to.mo, to.old.number+1
	v, caps := to.made.Validity(l.ctl), capturesWith(n.Served(), to.served)
	open := old.door.close(n.turn.draining)
	n.turn.drained()
	defer open(false)
	var back error
	was, served, err := func() (*model, bool, error) {
		n.opmu.Lock()
		defer n.opmu.Unlock()
		was, served, err := n.swap(old, l, mo, number, stated, saved, func() {
			v.Exposure = n.validity.Exposure
			n.res, n.tree, n.places, n.limits, n.validity, n.captures = to.res, to.tree, to.places, to.made.Limits, v, caps
		})
		if err == nil && saved != nil {
			// The move carried the snapshot as it does any state, less than whole. Nothing can refuse it here but the node's end.
			back = n.putBack(l, saved)
		}
		return was, served, err
	}()
	if err != nil {
		to.drop()
		return err
	}
	open(true)
	n.news.ring() // of a new life, or of a restore that moved the node to its level, now whole
	crashPoint(n.index, "left")
	old.end()
	if served {
		<-old.stopped // a connection made once the act is answered is the new life's
	}
	was.m.Stop()
	// The socket suits the new level's surface before the move is answered, so that a client that connects then is not
	// refused by the surface the node left.
	n.suitNow()
	return back
}

// swap makes l, over mo, the node's life number in place of old, with the operator's acts held off, and gives the model it
// replaced and whether old was serving; set makes the rest of the new level the node's, under the node's lock. From the
// taking of its state the machine replaced is at rest, so that what falls due meanwhile happens once: on mo's, or on it
// where the move fails.
func (n *Node) swap(old, l *life, mo *model, number int, stated bool, saved []byte, set func()) (*model, bool, error) {
	if err := n.serves(old); err != nil {
		return nil, false, err
	}
	crashPoint(n.index, "swapping")
	if n.timeout > 0 { // which the operator's lock holds still
		if err := l.ctl.SetTimeout(n.timeout); err != nil {
			return nil, false, err
		}
	}
	from, replaced := n.model.m, false
	defer func() {
		if !replaced {
			from.Resume()
		}
	}()
	dark, err := n.handOver(old, l, mo, saved)
	if err == nil && stated {
		err = mo.stated()
	}
	if err != nil {
		return nil, false, err
	}
	replaced = true
	mo.m.TakeConsoles(from)
	mo.m.TakeBackends(from)
	carried, over := n.unmodelled()
	n.mu.Lock()
	was := n.model
	set()
	n.model, n.dark = mo, dark
	n.life, n.carried, n.unlisted = l.begin(number), carried, over
	old.left = true
	served := old.serving
	n.mu.Unlock()
	n.dropPins()
	n.bmc.Rehome()
	old.stopSurfaces()
	n.poke()
	return was, served, nil
}

// handOver makes the state of the life old, and of the controllers held aside, that of the life l and of the machine mo
// holds, as far as they hold it, and gives the states held aside at l's level. A controller of both lives goes on with
// its boot and request log, and a relayed one down stays down. saved, where given, is handed over in the state's place.
func (n *Node) handOver(old, l *life, mo *model, saved []byte) (map[string]darkState, error) {
	snap, err := n.save(n.model.m.SaveAtRest)
	if err != nil {
		return nil, err
	}
	crashPoint(n.index, "saved")
	limits := n.model.bounded(old) // the state was saved within them; l's controllers check what they take
	if saved != nil {
		if err := n.hostRuns(); err != nil {
			return nil, err
		}
		snap, limits = saved, mo.bounded(l)
	}
	mo.raise(int(n.model.ids.Load())) // an entry armed at either level keeps an id of its own
	dark, err := mo.install(n.index, l, snap, limits, true)
	if err != nil {
		return nil, err
	}
	next := l.controllers()
	was, now := n.model.pl.Bundles[n.model.bundle].Controllers, mo.pl.Bundles[mo.bundle].Controllers
	for id, sim := range old.controllers() {
		if to, ok := next[id]; ok {
			to.Continue(sim)
		}
	}
	for id, sim := range next { // one that was dark too
		if was[id] != now[id] {
			sim.FirmwareChanged()
		}
	}
	for id, s := range dark {
		if was[id] != now[id] {
			s.d = s.d.FirmwareChanged(mo.pl.Sets[id].Capabilities.EventLog)
			dark[id] = s
		}
	}
	for id, r := range old.relays {
		if _, down := r.current(); down && l.relays[id] != nil {
			l.relays[id].halt()
		}
	}
	return dark, nil
}

// darkState is the durable state of a controller the node's level does not serve, held for a level that serves it
// again, and what it held out of step with the machine, if anything.
type darkState struct {
	d      controller.Durable
	desync *belief.State
}

// bounded are the bounds of the state of each controller l serves, and of each that another bundle of the platform has.
func (mo *model) bounded(l *life) map[string]bounds {
	out := map[string]bounds{}
	for _, b := range mo.pl.Bundles {
		for id := range b.Controllers {
			out[id] = asideBounds
		}
	}
	for id, sim := range l.controllers() {
		out[id] = bounds{store: sim.Storable(), reports: len(sim.Save().Reports), logs: sim.LogBound()}
	}
	return out
}

// barrier is a life's door to its controllers, which a move to another level or a restore closes: the requests past it
// end before the state is taken, and those that come meanwhile wait at it, refused once the node has moved and let in
// where the move failed or after a restore. A client that is slow to send or to read is cut rather than waited for.
type barrier struct {
	index int // the node's, for the test's hooks

	mu    sync.Mutex
	in    int           // the requests past it
	idle  chan struct{} // closed when the last of them leaves; nil when no move waits for that
	shut  chan struct{} // closed when the move is decided; nil while the door is open
	moved bool
	// failed is the life's crash, which ends every request past the door: none of them leaves.
	failed bool
	// closing is what each request past the door has called as the door closes, by the request, so that a move never waits
	// long on a slow client: it ends the body still streaming in, or hurries the answer being written.
	closing map[int]func()
	nextID  int
	// clocked ends as the requests past the door are to wait for the node's clock no longer. It is made as one asks for it,
	// and anew once the door has opened again.
	clocked context.Context
	unclock context.CancelFunc
}

// waitsUntil is what ends the waits for the node's clock of a request that is past the door.
func (b *barrier) waitsUntil() context.Context {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.waits()
}

// waits is waitsUntil with b.mu held.
func (b *barrier) waits() context.Context {
	if b.clocked == nil {
		b.clocked, b.unclock = context.WithCancel(context.Background())
	}
	return b.clocked
}

// hurry ends the waits for the node's clock of the requests that a move waits for, those yet to begin too.
func (b *barrier) hurry() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.idle != nil {
		b.waits()
		b.unclock()
	}
}

// enter lets a request through the door, or refuses it where it comes once the node has moved. One let through
// leaves, by what enter gives, once it has its answer; abort, where given, ends the body it still streams in should a
// move close the door first.
func (b *barrier) enter(abort func()) (leave func(), ok bool) {
	id, ok := b.pass(abort)
	return func() { b.leave(id) }, ok
}

// pass is enter by the request's id, which leave and waited take.
func (b *barrier) pass(abort func()) (id int, ok bool) {
	b.mu.Lock()
	for b.shut != nil {
		shut := b.shut
		b.mu.Unlock()
		crashPoint(b.index, "barred")
		<-shut // every move is decided: its deferred open runs on each way out
		b.mu.Lock()
	}
	defer b.mu.Unlock()
	if b.moved {
		return 0, false
	}
	b.in++
	b.nextID++
	if abort != nil {
		b.onClose(b.nextID, abort)
	}
	return b.nextID, true
}

// onClose has f called as the door closes, in place of what the request id had called. The caller holds b.mu.
func (b *barrier) onClose(id int, f func()) {
	if b.closing == nil {
		b.closing = map[int]func(){}
	}
	b.closing[id] = f
}

// waited has hurry called once a move waits for the answer to the request id, which is being written: at once where one
// does already. The request has not left.
func (b *barrier) waited(id int, hurry func()) {
	b.mu.Lock()
	waits := b.shut != nil
	if !waits {
		b.onClose(id, hurry)
	}
	b.mu.Unlock()
	if waits {
		hurry()
	}
}

// record lets through what a fault records of a request, or refuses it once the node has moved, as enter does; but it
// passes a door a move is draining, since the request it records may be one of those the move waits for.
func (b *barrier) record() bool {
	b.mu.Lock()
	for b.shut != nil && b.idle == nil {
		shut := b.shut
		b.mu.Unlock()
		<-shut
		b.mu.Lock()
	}
	defer b.mu.Unlock()
	if b.moved {
		return false
	}
	b.in++
	return true
}

// leave lets out the request entered as id, 0 for one that only records.
func (b *barrier) leave(id int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.closing, id)
	if b.in--; b.in == 0 && b.idle != nil {
		close(b.idle)
		b.idle = nil
	}
}

// fail lets a move waiting at the door go on: the life has crashed, and the requests past the door end with it.
func (b *barrier) fail() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.failed = true
	if b.idle != nil {
		close(b.idle)
		b.idle = nil
	}
}

// close shuts the door and waits for the requests past it to leave. What it returns opens the door again, the first
// time it is called: refusing every request where the node moved, or letting them in where it did not.
//
// waiting is called before it waits, where any request is past the door, with what ends the waits of those for the node's clock.
func (b *barrier) close(waiting func(hurry func())) func(moved bool) {
	b.mu.Lock()
	shut := make(chan struct{})
	b.shut = shut
	var idle chan struct{}
	if b.in > 0 && !b.failed {
		idle = make(chan struct{})
		b.idle = idle
	}
	closing := slices.Collect(maps.Values(b.closing))
	b.mu.Unlock()
	for _, f := range closing {
		f()
	}
	if idle != nil {
		waiting(b.hurry)
		crashPoint(b.index, "drain")
		<-idle
	}
	var once sync.Once
	return func(moved bool) {
		once.Do(func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			b.moved, b.shut = moved, nil
			if b.clocked != nil && b.clocked.Err() != nil {
				b.clocked, b.unclock = nil, nil
			}
			close(shut)
		})
	}
}

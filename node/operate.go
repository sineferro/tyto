// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"encoding/hex"
	"errors"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/belief"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/operator"
)

var (
	errController = operator.Invalid("no-controller", errors.New("node: no such controller"))
	errSnapshot   = operator.Invalid("not-snapshot", errors.New("node: not a snapshot this node could have saved"))
	errComputer   = operator.Invalid("no-computer", errors.New("node: no such computer"))
	errCall       = operator.Invalid("call-not-taken", errors.New("node: a controller that does not take the call"))
	errLinked     = errors.New("node: a plant drives the machine")
	errUnstated   = operator.Invalid("unstated-apply", errors.New("node: a failed apply the controller's set does not state"))
)

// ErrPower is a power act the machine did not take, or a node whose BMC powers no computer.
var ErrPower = errors.New("node: the machine did not take the power act")

// Powered says whether the computer the node's BMC powers is on, or has a transition pending; false for a node with none.
// The scenario runner reads it.
func (n *Node) Powered() bool {
	mo := n.modelNow()
	return mo != nil && mo.computer != "" && mo.m.Powered(mo.computer)
}

// computerPower is the power of each computer of the node's machine, by name, for the operator: what the machine shows, as
// its state read does, which a machine a level move has stopped still shows.
func (n *Node) computerPower() []operator.ComputerPower {
	mo := n.modelNow()
	in := mo.m.View()
	var rows []operator.ComputerPower
	for _, c := range slices.Sorted(maps.Keys(mo.pl.Hardware.Computers)) {
		v, _ := in.Value(statekey.Region(c, statekey.PowerRegion))
		rows = append(rows, operator.ComputerPower{Computer: c, Power: v.Text})
	}
	return rows
}

// Power turns the computer the node's BMC powers on or off through its machine, as an operator's act does: the firmware of
// an emulated BMC sees it only as the machine's lines show it. The scenario runner drives the computer with it.
func (n *Node) Power(on bool) error {
	mo := n.modelNow()
	if mo == nil || mo.computer == "" {
		return ErrPower
	}
	op := machine.Off
	if on {
		op = machine.On
	}
	if n.act(machine.Power{Computer: mo.computer, Op: op}).Outcome != machine.Applied {
		return ErrPower
	}
	return nil
}

// HoldsPower says whether the firmware of an emulated BMC holds its power line, as it does until a forced off is done; false
// for any other node, for a level line (asserted for as long as the computer is to be on), and where the emulator does not say.
// The scenario runner reads it.
func (n *Node) HoldsPower() bool {
	return n.bmc.HoldsPower()
}

// notHeld is err, of a clear that fails only where the node holds nothing under the id or the target it was given, as the
// operator answers it.
func notHeld(err error) error {
	if err == nil {
		return nil
	}
	return operator.Invalid("no-entry", err)
}

// act is a physical act on the node's machine, by the operator: never refused, an unsafe one having its consequence. A
// console write alone is the host's act, refused while the host does not run, and a network port must be one the served
// system lists.
// The controllers follow the machine's AC, and an AC cycle is a loss of it and its return in one instant. They are
// held down across an act that can change it, so that no request lands on either side of the change in the machine
// and the controllers.
func (n *Node) act(a machine.Act) machine.Result {
	defer n.operated()()
	return n.actHeld(a)
}

// cycle is an AC cycle of computer a controller asked for, done as the operator's is once a request has given its turn:
// the one that asked, or one that took the turn after it. That request is still under way, so the cycle never waits
// behind a move or a settling, which may wait for it, and the watch takes what the cycle changes; it may wait behind
// another act of the operator. Only the BMC hands a cycle on: a relayed controller refuses one.
func (n *Node) cycle(computer string) {
	n.opmu.Lock()
	defer n.opmu.Unlock()
	n.actHeld(machine.Reset{Target: computer, Class: machine.ACCycle})
}

// actHeld is act with the node's operations already held.
func (n *Node) actHeld(a machine.Act) machine.Result {
	if !n.model.made.Ported(a) {
		return machine.Result{Outcome: machine.Invalid}
	}
	c := machine.Command{From: machine.Source{Kind: machine.Operator}, Act: a}
	cycle, ok := a.(machine.Reset)
	cycles := ok && cycle.Class == machine.ACCycle
	if part := swapped(a); part != "" {
		if rp, replaces := a.(machine.Replace); replaces {
			if n.newNumbers(&rp, nil) != nil {
				return machine.Result{Outcome: machine.Invalid}
			}
			a = rp
		}
		return n.exchange(a, part)
	}
	if _, feeds := a.(machine.Feed); !feeds && !cycles {
		r := n.model.m.Do(c)
		n.bmc.Pressed(a)
		return r
	}
	return n.around(n.model.cutsAC(a) && n.model.m.Takes(c), cycles, func() machine.Result { return n.model.m.Do(c) })
}

// console takes what was typed to computer's console, as its host does. It waits for the operator's other acts, so that a
// move to another level hands on no input already read.
func (n *Node) console(computer string) ([]byte, error) {
	n.opmu.Lock()
	defer n.opmu.Unlock()
	b, ok := n.model.m.Typed(computer)
	if !ok {
		return nil, errComputer
	}
	return b, nil
}

// acOff says whether the node's machine has lost AC, which takes the power of its controllers.
func (n *Node) acOff() bool { return n.model.acOff() }

// cutsAC says whether a, a Feed or an AC cycle, takes the machine's AC.
func (mo *model) cutsAC(a machine.Act) bool {
	if f, ok := a.(machine.Feed); ok {
		return !f.On && mo.m.CutsAC(f.Feed)
	}
	r, _ := a.(machine.Reset)
	_, known := mo.pl.Hardware.Computers[r.Target]
	return known
}

func (mo *model) acOff() bool {
	v, _ := mo.m.View().Value(statekey.UnitPower)
	return v.Text == statekey.ACOff
}

// Running is the places of the resources the node serves that show a controller's clock.
func (n *Node) Running() []controller.Place {
	var out []controller.Place
	for _, sim := range n.lifeNow().controllers() {
		out = append(out, sim.Running()...)
	}
	return out
}

// call makes an operator's call on a controller of the node's life, outside every request. Only the BMC judges
// writes, so only it locks down; a reset brings a down relayed controller back composed anew.
func (n *Node) call(id string, c operator.Call) error {
	defer n.operated()()
	l := n.lifeNow()
	if e := n.behind; e != nil && id == string(e.id) {
		if c != operator.CallReset && c != operator.CallFactoryDefault {
			return errHMCEmulated
		}
		return e.reset(c == operator.CallFactoryDefault)
	}
	sim, ok := l.controllers()[id]
	switch {
	case !ok:
		return errController
	case c == operator.CallLockdown || c == operator.CallUnlock:
		if id != string(answerer.BMC) {
			return errCall
		}
		sim.Lockdown(c == operator.CallLockdown)
		return nil
	case c == operator.CallReportsStop || c == operator.CallReportsRun:
		if err := sim.StopReports(c == operator.CallReportsStop); err != nil {
			return operator.Conflict("no-reports", err)
		}
		return nil
	case n.model.m.Out(id):
		return errOut
	}
	if r, ok := l.relays[answerer.ID(id)]; ok {
		if _, down := r.current(); down {
			return r.revive(l.ctx, c == operator.CallFactoryDefault)
		}
	}
	if id == string(answerer.BMC) {
		return n.bmc.reset(c != operator.CallReset)
	}
	reset(sim, c == operator.CallFactoryDefault)
	return nil
}

// reset resets a simulated controller, to factory where factory.
func reset(sim *controller.Sim, factory bool) {
	if factory {
		sim.FactoryDefault()
		return
	}
	sim.Reset()
}

// applyFails arms the next apply of the settings the controller id stages to fail with message, which its set states,
// leaving them as the set says.
func (n *Node) applyFails(id, message string) error {
	defer n.operated()()
	_, ok := n.lifeNow().controllers()[id]
	switch {
	case !ok:
		return errController
	case id != string(answerer.BMC) || n.model.computer == "":
		return errCall
	}
	r := n.actHeld(machine.Fault{Target: n.model.computer, Name: statekey.FaultApplyFails, Arg: message})
	if r.Outcome == machine.Invalid {
		return errUnstated
	}
	return operator.Carried(r)
}

// appendLog appends the entry its model names entry to the log named log of the controller id names, as an operator's
// act with no cause.
func (n *Node) appendLog(id, log, entry string) error {
	defer n.operated()()
	sim, ok := n.lifeNow().controllers()[id]
	switch {
	case !ok:
		return errController
	case n.emulatedOf(answerer.ID(id)) != nil:
		return errHMCEmulated
	case n.model.m.Out(id):
		return errOut
	}
	err := sim.AppendLog(log, entry)
	switch {
	case errors.Is(err, controller.ErrNotLogged):
		return operator.Conflict("not-logged", err)
	case errors.Is(err, controller.ErrLogEntry):
		return operator.Invalid("no-log-entry", err)
	case errors.Is(err, controller.ErrLog):
		return operator.Invalid("no-log", err)
	}
	return err
}

// desyncs is the node's controllers' desync, as the operator arms and reads it: at the node's level, each act waiting
// for the operator's others, so that none falls between a level's taking of the state and its new level's taking it up.
// What a dark controller holds is read and cleared as the controllers' at the level are.
type desyncs struct{ n *Node }

// at is the node's model and the desync held aside, held from the operator's other acts until done is called.
func (d desyncs) at() (mo *model, aside map[string]*belief.State, done func()) {
	d.n.opmu.Lock()
	aside = map[string]*belief.State{}
	for id, s := range d.n.dark {
		if s.desync != nil {
			aside[id] = s.desync
		}
	}
	return d.n.model, aside, d.n.opmu.Unlock
}

// Arm arms effect of controller: a controller of the node whose set does not desync is a conflict, one the node has
// not a bad request.
func (d desyncs) Arm(controller string, a belief.Arm) (int, error) {
	mo, _, done := d.at()
	defer done()
	if _, ok := mo.pl.Sets[controller]; !ok {
		return 0, errController
	}
	b, ok := mo.beliefs[answerer.ID(controller)]
	if !ok {
		return 0, operator.Conflict("no-desync")
	}
	id, err := b.Arm(a)
	switch {
	case errors.Is(err, belief.ErrFull):
		err = operator.Conflict("desync-full", err)
	case errors.Is(err, belief.ErrRule):
		err = operator.Invalid("no-effect", err)
	}
	return id, err
}

// Clear clears the armed entry id wherever it is held.
func (d desyncs) Clear(id int) error {
	mo, aside, done := d.at()
	defer done()
	for _, b := range mo.beliefs {
		if b.Clear(id) == nil {
			return nil
		}
	}
	for _, s := range aside {
		if s.Clear(id) == nil {
			return nil
		}
	}
	return notHeld(belief.ErrNoID)
}

func (d desyncs) ClearAll() {
	mo, aside, done := d.at()
	defer done()
	for _, b := range mo.beliefs {
		b.ClearAll()
	}
	for _, s := range aside {
		s.ClearAll()
	}
}

// Report is each controller's report, a dark one's included, in the order of their names.
func (d desyncs) Report() []belief.Report {
	mo, aside, done := d.at()
	defer done()
	out := map[string]belief.Report{}
	for id, b := range mo.beliefs {
		out[string(id)] = b.Report()
	}
	truth := mo.m.View()
	for id, s := range aside {
		out[id] = s.Report(id, truth)
	}
	d.n.surfaceRows(mo, truth, out)
	var reports []belief.Report
	for _, id := range slices.Sorted(maps.Keys(out)) {
		reports = append(reports, out[id])
	}
	return reports
}

// backend is the node as the operator API reads and acts on it.
func (n *Node) backend() operator.Backend {
	b := operator.Backend{Validity: n.Validity, Seed: hex.EncodeToString(n.cfg.Seed), Requests: readable(n.requests),
		RedfishLog:  readable(n.redfishLog),
		RoostDigest: n.cfg.RoostDigest, RoostRevision: n.cfg.RoostRevision, Captures: n.Served, Emulated: n.emulates,
		Clock: acted{n.clk, n}, SessionTimeout: n.setTimeout,
		Faults: faultTable{n.faults, n.ipmi != nil}, Pin: n.pin, Unpin: n.unpin, Schedule: n.sched,
		ReadGuard: readGuard}
	if n.ipmi != nil {
		b.IPMILog = readable(n.ipmiLog)
	}
	if n.modelNow() != nil { // the watch may move the level as the API is made
		b.Attestation = attests{n}
		b.Power, b.Machine, b.Changes, b.Clocks = n.computerPower, n.machineState, n.machineChanges, n.controllerClocks
		b.Stirs, b.Real = n.stirs, n.base
		b.Numbers, b.Renumber = n.numbers, n.renumber
		b.Structure, b.Presentation = n.machineStructure, n.machinePresentation
		if n.cfg.GraphQL {
			b.Ask = n.ask
		}
		b.Replace = n.replace
		b.Alarms, b.AlarmAct = n.alarms, n.actOnAlarms
		b.Act, b.Controller, b.Snapshot, b.Restore, b.Log = n.operatorAct, n.call, n.snapshot, n.restore, n.appendLog
		b.RestoreCheck = n.restoreCheck
		b.ApplyFails = n.applyFails
		b.Console = n.console
		b.Desync = desyncs{n}
		b.Surfaces = surfaces{n}
		b.Updates = n.updates()
		b.RestoreBytes = machine.MaxSnapshot + maxDurable
		if n.cfg.Level != nil && n.cfg.view == nil {
			b.Level = n.level
		}
		if n.behind != nil {
			refuseSimulatedHMC(&b)
		}
		n.bmc.refuse(&b) // after the one behind it, so that the BMC's word wins
	}
	return b
}

// make is the status the node's own operator API answers act with body with, and the reason it gives where it refuses
// with one. An act that panics is the node's crash, which its API has noted, and an entry that failed.
func (n *Node) make(act string, body []byte) (status int, reason string) {
	defer caught(func() { status, reason = http.StatusInternalServerError, "" })
	if act == "level" {
		defer n.turn.hastes()() // the advance that made it due answers only after it, and nobody else may move the clock
	}
	status, reason, err := operator.Do(n.handler(), act, body)
	n.followUpdates() // a reset that the act lets a controller make comes before the entry after it
	if err != nil {
		return http.StatusInternalServerError, ""
	}
	return status, reason
}

// handler is the node's operator API, built once.
func (n *Node) handler() http.Handler {
	n.apiOnce.Do(func() { n.api = n.guarded(operator.Handler(n.tokensNow, n.backend())) })
	return n.api
}

// scheduling is the node as its schedule knows it.
func (n *Node) scheduling() scheduling {
	return scheduling{index: n.index, clk: n.clk, make: n.make, log: n.log,
		instant: n.nextUpdate, follow: n.followUpdates,
		crashed: func() { n.crashNow("schedule") }, failure: n.news.ring,
		refuses: func(act string) error {
			if act == "clock-scale" {
				return n.hostTime()
			}
			return nil
		}}
}

// nextUpdate is the next instant after now at which an update of a controller's goes on.
func (n *Node) nextUpdate(now time.Time) (next time.Time, any bool) {
	for _, sim := range n.lifeNow().controllers() {
		if at, ok := sim.NextUpdate(now); ok && (!any || at.Before(next)) {
			next, any = at, true
		}
	}
	return next, any
}

// followUpdates has the updates go on as far as the machine now stands, with the resets that the controllers make by themselves
// for them. The operator's lock is not held.
func (n *Node) followUpdates() {
	sims := n.lifeNow().controllers()
	for _, id := range slices.Sorted(maps.Keys(sims)) {
		sims[id].FollowUpdates()
	}
}

// acted is the node clock as the operator drives it: an advance waits for the operator's other acts, so that none
// steps the clock between a level's taking of the machine's state and its new machine's taking it up. The schedule makes
// the steps, and its entries that they bring due.
type acted struct {
	*clock.Scaled
	n *Node
}

// Advance answers once the node has taken into account the firmware the advance made active, as an act does.
func (c acted) Advance(d time.Duration) error {
	if err := c.n.hostTime(); err != nil {
		return err
	}
	before := c.n.activesNow()
	// The sockets are suited outside the operator's lock: each follows its surface by itself, and a move needs that lock.
	err := c.n.sched.advance(d, c.step, c.n.suitNow)
	if !maps.Equal(before, c.n.activesNow()) {
		c.n.settle()
	}
	return err
}

// SetScale is refused for a node whose host the guest's RTC runs, and while a plant says the scale.
func (c acted) SetScale(f float64) error {
	if err := c.n.hostTime(); err != nil {
		return err
	}
	if c.n.edge != nil && c.n.edge.linked.Load() {
		return operator.Conflict("linked", errLinked)
	}
	return c.Scaled.SetScale(f)
}

func (c acted) step(d time.Duration) error {
	c.n.opmu.Lock()
	defer c.n.opmu.Unlock()
	return c.Scaled.Advance(d)
}

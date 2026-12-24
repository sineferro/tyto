// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"encoding/hex"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/belief"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/internal/nodeclock"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/operator"
)

var (
	errController = operator.Invalid("no-controller", errors.New("node: no such controller"))
	errSnapshot   = operator.Invalid("not-snapshot", errors.New("node: not a snapshot this node could have saved"))
	errComputer   = operator.Invalid("no-computer", errors.New("node: no such computer"))
	errCall       = operator.Invalid("call-not-taken", errors.New("node: a controller that does not take the call"))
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
		v, _ := in.Value(machine.Region(c, machine.PowerRegion))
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
	return n.bmc.holdsPower()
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
// console write alone is the host's act, refused while the host does not run, and a cable's port must be one the served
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
	if c, ok := a.(machine.Cable); ok && !n.model.cabled(c) {
		return machine.Result{Outcome: machine.Invalid}
	}
	c := machine.Command{From: machine.Source{Kind: machine.Operator}, Act: a}
	cycle, ok := a.(machine.Reset)
	cycles := ok && cycle.Class == machine.ACCycle
	if rp, ok := a.(machine.Replace); ok {
		return n.replace(c, rp.Component)
	}
	if _, feeds := a.(machine.Feed); !feeds && !cycles {
		r := n.model.m.Do(c)
		n.bmc.pressed(a)
		return r
	}
	return n.around(n.model.cutsAC(a), cycles, func() machine.Result { return n.model.m.Do(c) })
}

// replace is the act c, which replaces part. A BMC whose own image lights again with it boots afresh, as whatever was open
// with it is over, and is held down across the act so that it answers nothing before that boot.
func (n *Node) replace(c machine.Command, part string) machine.Result {
	by := ""
	if n.model.dark(answerer.BMC) {
		release := n.current().Hold()
		defer func() { release(by) }() // deferred, as in acHeld
	}
	r := n.model.m.Do(c)
	if r.Outcome == machine.Applied {
		n.att.armed.ClearPart(part)
	}
	crashPoint(n.index, "act")
	if !n.model.dark(answerer.BMC) {
		by = controller.ByRecovery
	}
	return r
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
		return !f.On && mo.pl.Hardware.Power.Sources[f.Feed].External
	}
	r, _ := a.(machine.Reset)
	_, known := mo.pl.Hardware.Computers[r.Target]
	return known
}

func (mo *model) acOff() bool {
	v, _ := mo.m.View().Value(machine.UnitPower)
	return v.Text == machine.ACOff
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
	}
	if r, ok := l.relays[answerer.ID(id)]; ok {
		if _, down := r.current(); down {
			return r.revive(l.ctx)
		}
	}
	if id == string(answerer.BMC) {
		return n.bmc.reset(c != operator.CallReset)
	}
	if c == operator.CallReset {
		sim.Reset()
	} else {
		sim.FactoryDefault()
	}
	return nil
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
	r := n.actHeld(machine.Fault{Target: n.model.computer, Name: machine.FaultApplyFails, Arg: message})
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

// updates is the node's firmware updates as the operator reads them: its ledger, which a level move keeps.
func (n *Node) updates() *operator.Updates {
	takes := func() bool { return n.model.updates() }
	phases := func() bool { return n.model.phased("") }
	l, none, unphased := n.ledger, operator.Conflict("no-updates"), operator.Conflict("no-phases")
	return &operator.Updates{
		Expected: ledgerTable[update.Expectation]{n, takes, none, n.expect, l.ClearExpect, l.ClearExpects},
		Refusals: ledgerTable[update.Arming]{n, takes, none, n.refuse, l.ClearRefuse, l.ClearRefuses},
		Stalls:   ledgerTable[update.Stalling]{n, phases, unphased, n.stall, l.ClearStall, l.ClearStalls},
		Report:   l.Report, Counts: l.Counts,
	}
}

// ledgerTable is a table of the node's ledger as the operator arms and clears it.
type ledgerTable[A any] struct {
	n     *Node
	used  func() bool // whether a controller of the node could use an entry
	none  error       // the conflict where none could
	arm   func(A) (int, error)
	clear func(id int) error
	all   func()
}

// do is f, waiting for the operator's other acts, on a node a controller of which could use an entry; on any other, a
// conflict.
func (t ledgerTable[A]) do(f func() error) error {
	t.n.opmu.Lock()
	defer t.n.opmu.Unlock()
	if !t.used() {
		return t.none
	}
	return f()
}

func (t ledgerTable[A]) Arm(a A) (id int, err error) {
	err = t.do(func() error { id, err = t.arm(a); return err })
	return id, err
}

func (t ledgerTable[A]) Clear(id int) error {
	return t.do(func() error { return notHeld(t.clear(id)) })
}

func (t ledgerTable[A]) ClearAll() error { return t.do(func() error { t.all(); return nil }) }

// errNoRefusal is an expectation of a refusal no controller of the node states.
var errNoRefusal = operator.Invalid("no-refusal", errors.New("node: a refusal no controller states"))

// errComponent is a refusal armed for a component no controller it may apply to flashes.
var errComponent = operator.Invalid("no-component",
	errors.New("node: no such component flashed by a controller that takes updates"))

// expect has the ledger hold e. One it cannot take for want of room, or of a digest already held, is a conflict.
func (n *Node) expect(e update.Expectation) (int, error) {
	if e.Refuse != "" && !n.model.refusesAs("", e.Refuse) {
		return 0, errNoRefusal
	}
	id, err := n.ledger.Expect(e)
	switch {
	case errors.Is(err, update.ErrExpectFull):
		err = operator.Conflict("expectations-full", err)
	case errors.Is(err, update.ErrExpectRepeat):
		err = operator.Conflict("already-expected", err)
	}
	return id, err
}

// refuse arms the refusal a names, at the node's time. The form must be one a controller that takes updates states, and
// the controller and component, where given, ones of the node's, the component flashed by a controller the refusal may
// apply to: any other is a bad request. A controller that takes no updates, and a node that holds all the refusals it can,
// are conflicts.
func (n *Node) refuse(a update.Arming) (int, error) {
	mo := n.model
	set, ok := mo.pl.Sets[a.Controller]
	switch {
	case a.Controller != "" && !ok:
		return 0, errController
	case ok && set.Capabilities.FirmwareUpdate == nil:
		return 0, operator.Conflict("no-capability")
	case a.Component != "" && !mo.flashes(a.Controller, a.Component):
		return 0, errComponent
	case !mo.refusesAs(a.Controller, a.Form):
		return 0, errNoRefusal
	}
	id, err := n.ledger.Refuse(a, n.clk.Now())
	if errors.Is(err, update.ErrArmFull) {
		err = operator.Conflict("arms-full", err)
	}
	return id, err
}

// stall arms the stall s names, at the node's time, as refuse arms a refusal: the controller and component, where given,
// must be the node's, the component flashed by a controller the stall may apply to. A node no controller of which, of
// those it may apply to, runs its updates in phases is a conflict.
func (n *Node) stall(s update.Stalling) (int, error) {
	mo := n.model
	_, ok := mo.pl.Sets[s.Controller]
	switch {
	case s.Controller != "" && !ok:
		return 0, errController
	case !mo.phased(s.Controller):
		return 0, operator.Conflict("no-phases")
	case s.Component != "" && !mo.flashes(s.Controller, s.Component):
		return 0, errComponent
	}
	id, err := n.ledger.Stall(s, n.clk.Now())
	if errors.Is(err, update.ErrArmFull) {
		err = operator.Conflict("arms-full", err)
	}
	return id, err
}

// backend is the node as the operator API reads and acts on it.
func (n *Node) backend() operator.Backend {
	b := operator.Backend{Validity: n.Validity, Seed: hex.EncodeToString(n.cfg.Seed), Requests: readable(n.requests),
		RedfishLog:  readable(n.redfishLog),
		RoostDigest: n.cfg.RoostDigest, RoostRevision: n.cfg.RoostRevision, Captures: n.Served,
		Clock: acted{n.clk, n}, SessionTimeout: n.setTimeout,
		Faults: faultTable{n.faults, n.ipmi != nil}, Pin: n.pin, Unpin: n.unpin, Schedule: n.sched,
		ReadGuard: readGuard}
	if n.ipmi != nil {
		b.IPMILog = readable(n.ipmiLog)
	}
	if n.model != nil {
		b.Attestation = attests{n}
		b.Power, b.Machine, b.Changes, b.Clocks = n.computerPower, n.machineState, n.machineChanges, n.controllerClocks
		b.Act, b.Controller, b.Snapshot, b.Restore, b.Log = n.act, n.call, n.snapshot, n.restore, n.appendLog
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

// acted is the node clock as the operator drives it: an advance waits for the operator's other acts, so that none
// steps the clock between a level's taking of the machine's state and its new machine's taking it up.
//
// An advance past the due instant of an entry of the schedule is made in steps, each ending at the next instant an entry
// falls due, where it lets go of the operator's lock and fires what is due, waiting for what another goroutine's firing
// makes of it: so the act sees the clock at its entry's instant, what it starts counts from there, and the advance
// answers once every entry it brought due has answered. With nothing due in the advance it is one step.
type acted struct {
	*nodeclock.Scaled
	n *Node
}

// Advance answers once the node has taken into account the firmware the advance made active, as an act does.
func (c acted) Advance(d time.Duration) error {
	if err := c.n.hostTime(); err != nil {
		return err
	}
	before := c.n.activesNow()
	err := c.advance(d)
	if !maps.Equal(before, c.n.activesNow()) {
		c.n.settle()
	}
	return err
}

// SetScale is refused for a node whose host the guest's RTC runs.
func (c acted) SetScale(f float64) error {
	if err := c.n.hostTime(); err != nil {
		return err
	}
	return c.Scaled.SetScale(f)
}

func (c acted) advance(d time.Duration) error {
	for {
		step := d
		now := c.Now()
		// One past the last instant is refused whole, by a single step, before it moves the clock or fires an entry.
		if due, ok := c.n.sched.after(now); ok && !now.Add(d).After(nodeclock.Last) {
			step = min(d, due.Sub(now))
		}
		err := c.step(step)
		// Outside the operator's lock: the socket follows the surface by itself, and a move needs that lock.
		c.n.suitNow()
		// Fired on a refused step too: the base clock may have reached an entry while the step waited.
		c.n.firing.Add(1)
		c.n.sched.drain()
		c.n.firing.Add(-1)
		if err != nil {
			return err
		}
		if d -= step; d <= 0 {
			return nil
		}
	}
}

func (c acted) step(d time.Duration) error {
	c.n.sched.advancing.Add(1)
	defer c.n.sched.advancing.Add(-1)
	c.n.opmu.Lock()
	defer c.n.opmu.Unlock()
	return c.Scaled.Advance(d)
}

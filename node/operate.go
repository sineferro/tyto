// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"bytes"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"maps"
	"slices"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/belief"
	"github.com/sineferro/tyto/internal/jsonwalk"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/operator"
	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/answerer"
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
// an emulated BMC sees it only as the machine's lines show it.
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
func (n *Node) HoldsPower() bool {
	e, ok := n.bmc.(*emulatedBMC)
	if !ok {
		return false
	}
	if l, ok := e.lines["power-out"]; !ok || l.Mode == platform.LineLevel {
		return false
	}
	on, err := e.c.LineLevel("power-out")
	return err == nil && on
}

// notHeld is err, of a clear that fails only where the node holds nothing under the id or the target it was given, as the
// operator answers it.
func notHeld(err error) error {
	if err == nil {
		return nil
	}
	return operator.Invalid("no-entry", err)
}

// maxUnmodelled is the most unmodelled writes a node lists, as each of its controllers does.
const maxUnmodelled = 1024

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
		if e, ok := n.bmc.(*emulatedBMC); ok {
			e.pressed(a)
		}
		return r
	}
	return n.around(n.model.cutsAC(a), cycles, func() machine.Result { return n.model.m.Do(c) })
}

// replace is the act c, which replaces part. A BMC whose own image lights again with it boots afresh, as whatever was open
// with it is over, and is held down across the act so that it answers nothing before that boot.
func (n *Node) replace(c machine.Command, part string) machine.Result {
	release := func(string) {}
	if n.model.dark(answerer.BMC) {
		release = n.current().Hold()
	}
	r := n.model.m.Do(c)
	if r.Outcome == machine.Applied {
		n.att.armed.ClearPart(part)
	}
	crashPoint(n.index, "act")
	by := ""
	if !n.model.dark(answerer.BMC) {
		by = controller.ByRecovery
	}
	release(by)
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

// holdControllers holds each controller of the life down, the BMC only where bmc is set, but a relayed one down after a
// panic, and gives what releases them, booting them where by names the act that the reboot is by. A relayed controller
// that panics while held stays down, its reports halted, until the operator resets it.
func (n *Node) holdControllers(bmc bool) func(by string) {
	n.mu.Lock()
	l := n.life
	n.mu.Unlock()
	return l.hold(bmc)
}

func (l *life) hold(bmc bool) func(by string) {
	var releases []func(string)
	for id, sim := range l.controllers() {
		if !bmc && id == string(answerer.BMC) {
			continue
		}
		r, relayed := l.relays[answerer.ID(id)]
		if relayed {
			if _, down := r.current(); down {
				continue
			}
		}
		release := sim.Hold()
		releases = append(releases, func(by string) {
			release(by)
			if relayed {
				r.rehalt()
			}
		})
	}
	return func(by string) {
		for _, release := range releases {
			release(by)
		}
	}
}

func (l *life) controllers() map[string]*controller.Sim {
	out := map[string]*controller.Sim{string(answerer.BMC): l.ctl}
	for id, r := range l.relays {
		out[string(id)] = r.Owner()
	}
	return out
}

// Running is the places of the resources the node serves that show a controller's clock.
func (n *Node) Running() []controller.Place {
	n.mu.Lock()
	l := n.life
	n.mu.Unlock()
	var out []controller.Place
	for _, sim := range l.controllers() {
		out = append(out, sim.Running()...)
	}
	return out
}

// call makes an operator's call on a controller of the node's life, outside every request. Only the BMC judges
// writes, so only it locks down; a reset brings a down relayed controller back composed anew.
func (n *Node) call(id string, c operator.Call) error {
	defer n.operated()()
	n.mu.Lock()
	l := n.life
	n.mu.Unlock()
	if e := n.hmc; e != nil && id == string(e.id) {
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
	n.mu.Lock()
	l := n.life
	n.mu.Unlock()
	_, ok := l.controllers()[id]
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
	n.mu.Lock()
	l := n.life
	n.mu.Unlock()
	sim, ok := l.controllers()[id]
	switch {
	case !ok:
		return errController
	case n.hmc != nil && id == string(n.hmc.id):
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

// unmodelled are the node's unmodelled writes across its lives, and how many found no room in the list.
func (n *Node) unmodelled() ([]operator.Unmodelled, int) {
	n.mu.Lock()
	l, rows, over := n.life, slices.Clone(n.carried), n.unlisted
	n.mu.Unlock()
	if rows == nil {
		rows = []operator.Unmodelled{}
	}
	cs := l.controllers()
	for _, id := range slices.Sorted(maps.Keys(cs)) {
		rows, over = folded(rows, over, cs[id].Unmodelled(), cs[id].Unlisted())
	}
	return rows, over
}

// carry keeps the unmodelled writes, and the count of request-log entries given way, of a controller the node replaces
// within its life.
func (n *Node) carry(us []controller.Unmodelled, unlisted, dropped int) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.carried, n.unlisted = folded(n.carried, n.unlisted, us, unlisted)
	n.dropped += dropped
}

// folded is rows and over with us and unlisted added: a write already listed counted again, a new one listed while
// there is room, and counted over the list's bound when there is none.
func folded(rows []operator.Unmodelled, over int, us []controller.Unmodelled, unlisted int) (
	[]operator.Unmodelled, int) {
	over += unlisted
	for _, u := range us {
		i := slices.IndexFunc(rows, func(r operator.Unmodelled) bool {
			return r.Method == u.Method && r.Path == u.Path && r.Property == u.Property
		})
		switch {
		case i >= 0:
			rows[i].Count += u.Count
		case len(rows) < maxUnmodelled:
			rows = append(rows, operator.Unmodelled{Method: u.Method, Path: u.Path, Property: u.Property, Count: u.Count})
		default:
			over += u.Count
		}
	}
	return rows, over
}

// A snapshot of a modelled node is one JSON object:
//
//	{"format": 1, "machine": <the machine's snapshot>,
//	 "controllers": {"<id>": <the controller's durable state>},
//	 "desync": {"<id>": <what the controller holds out of step with the machine>}}
//
// It holds each controller the node serves, and each it holds aside, dark at its level. desync is there only where a
// controller holds something out of step, so the snapshot of a node that never desynced is as it was before desync was.
//
// It bears credentials: each account's password as its digest. It holds no pin: pins bypass the node, and a restore
// drops them.
type snapshotForm struct {
	Format      int                       `json:"format"`
	Machine     jsontext.Value            `json:"machine"`
	Controllers map[string]jsontext.Value `json:"controllers"`
	Desync      map[string]jsontext.Value `json:"desync,omitempty"`
}

func (n *Node) snapshot() ([]byte, error) {
	n.opmu.Lock()
	defer n.opmu.Unlock()
	var state bytes.Buffer
	out, err := n.save(func(w io.Writer, with func()) error { return n.model.m.Save(io.MultiWriter(w, &state), with) })
	if err != nil {
		return nil, errors.Join(operator.ErrUnavailable, err)
	}
	if n.vm == nil {
		return out, nil
	}
	// Judged by what it holds, as a restore judges it: the computer itself may have gone on since.
	img, err := n.model.m.Prepare(&state)
	if err != nil {
		return nil, errors.Join(operator.ErrUnavailable, err)
	}
	if n.holdsHost(img) {
		return nil, operator.Conflict("host-on", errHostRuns)
	}
	return out, nil
}

// save is the node's snapshot, the machine's part written by of, taken with the operator's acts held off. The machine and the
// controllers are saved in the BMC's turn at writes, which no write and no countdown of its own can then land between. That
// turn never waits for the operator's lock, so that it is safe to wait for here.
func (n *Node) save(of func(io.Writer, func()) error) ([]byte, error) {
	if err := snapshotFault(); err != nil {
		return nil, err
	}
	n.mu.Lock()
	l, dark := n.life, n.dark
	n.mu.Unlock()
	defer l.ctl.Pause()()
	var m bytes.Buffer
	desync := map[string]jsontext.Value{}
	var held error
	if err := of(&m, func() {
		for id, b := range n.model.beliefs {
			d, err := b.Save()
			held = errors.Join(held, err)
			if d != nil {
				desync[string(id)] = d
			}
		}
	}); err != nil || held != nil {
		return nil, errors.Join(err, held)
	}
	crashPoint(n.index, "machine saved")
	s := snapshotForm{Format: 1, Machine: m.Bytes(), Controllers: map[string]jsontext.Value{}, Desync: desync}
	states := map[string]controller.Durable{}
	for id, sim := range l.controllers() {
		states[id] = sim.Save()
	}
	for id, h := range dark {
		states[id] = h.d
		if h.desync == nil {
			continue
		}
		d, err := h.desync.Encode()
		if err != nil {
			return nil, err
		}
		if d != nil {
			desync[id] = d
		}
	}
	for id, d := range states {
		b, err := d.Encode()
		if err != nil {
			return nil, err
		}
		s.Controllers[id] = b
	}
	return jsonv2.Marshal(s, jsonv2.Deterministic(true))
}

// bounds are the most entries a controller's state may hold: values in its store, and report entries.
type bounds struct{ store, reports, logs int }

// maxDurable is the most bytes a restore's body may hold beside the machine's snapshot: the controllers' states, which
// are also bounded entry by entry.
const maxDurable = 16 << 20

// The most bytes of a controller's id, and of the snapshot's format number, as written, quotes included.
const (
	maxID     = 8 << 10
	maxFormat = 32
)

// readSnapshot reads a node's snapshot of the controllers limits names, each list within its bound: the machine's
// part, raw, each controller's durable state, what each controller believers names holds out of step, and that of each
// controller aside names, for a level that serves it. Every member but desync must be there once, and no other.
// It reads the snapshot once, in place, refusing what breaks a bound as soon as it is met.
func readSnapshot(b []byte, limits map[string]bounds, believers map[answerer.ID]*belief.Machine,
	held map[string]bool) ([]byte, map[string]controller.Durable, map[answerer.ID]*belief.State,
	map[string]*belief.State, error) {
	w := jsonwalk.New(b)
	var (
		format int
		m      []byte
		out    = map[string]controller.Durable{}
		states = map[answerer.ID]*belief.State{}
		aside  = map[string]*belief.State{}
		seen   = map[string]bool{}
	)
	fields := map[string]func() error{
		"format": func() (err error) { format, err = w.Int(maxFormat); return err },
		"machine": func() (err error) {
			if w.Kind() != '{' {
				return jsonwalk.ErrShape
			}
			m, err = w.Raw(machine.MaxSnapshot)
			return err
		},
		"controllers": func() error {
			return w.Members(maxID, func(id string) error {
				lim, ok := limits[id]
				if _, twice := out[id]; !ok || twice {
					return jsonwalk.ErrShape
				}
				d, err := controller.ReadDurable(w, lim.store, lim.reports, lim.logs)
				out[id] = d
				return err
			})
		},
		"desync": func() error {
			return w.Members(maxID, func(id string) error {
				_, believes := believers[answerer.ID(id)]
				_, twice := states[answerer.ID(id)]
				if _, again := aside[id]; twice || again || !believes && !held[id] {
					return jsonwalk.ErrShape
				}
				st, err := belief.Read(w)
				if believes {
					states[answerer.ID(id)] = st
				} else {
					aside[id] = st
				}
				return err
			})
		},
	}
	err := w.Members(maxFormat, func(name string) error {
		f, ok := fields[name]
		if !ok || seen[name] {
			return jsonwalk.ErrShape
		}
		seen[name] = true
		return f()
	})
	if err == nil {
		err = w.End()
	}
	if err != nil || !seen["machine"] || !seen["controllers"] || format != 1 ||
		len(out) != len(limits) || len(b)-len(m) > maxDurable {
		return nil, nil, nil, nil, errSnapshot
	}
	return m, out, states, aside, nil
}

// restore makes a snapshot the node's state, whole, or changes nothing. Every pin is dropped: a pin bypasses the
// node's state, so it is no part of a snapshot, and one left standing would hide what was restored. A snapshot without
// AC leaves the controllers unpowered, their sessions gone; one with AC finds them ready, with no boot. The state of a
// controller held aside is held within its bounds, and checked whole only by a level that serves it again.
//
// A restore is one step to the node's clients, as a move to another level is: the requests under way end before the
// state is taken, and those that come meanwhile wait, answered on the state restored, or on the old one where the
// restore fails. A body still streaming in, a firmware upload's, is cut, so that a slow client never holds it up; a
// snapshot the node would refuse is refused before that, and leaves the requests under way alone. The operator's acts
// are held off only while the state is checked and taken. A panic while it is taken may leave the machine restored and
// the controllers not; the crash then restarts them with the state they held.
func (n *Node) restore(b []byte) error {
	n.levelmu.Lock()
	defer n.unlockLevel()
	n.mu.Lock()
	l := n.life
	n.mu.Unlock()
	if err := n.restorable(l, b); err != nil {
		return err
	}
	open := l.door.close(func() { n.draining(true) })
	n.draining(false)
	defer open(false)
	changed, err := func() (bool, error) {
		n.opmu.Lock()
		defer n.opmu.Unlock()
		before := n.activesNow()
		if err := n.restoreIn(l, b); err != nil {
			return false, err
		}
		// Ended before the door opens, as a request let in reads the surface's copy, which until then is the state
		// before; and with the operator's acts held off, so that a set of the surface made since the state was taken
		// stands.
		for _, s := range l.surfaces() {
			s.Reset()
		}
		if l.ipmi != nil {
			l.ipmi.engine.End()
		}
		crashPoint(n.index, "restored")
		return !maps.Equal(before, n.activesNow()), nil
	}()
	if err != nil {
		return err
	}
	open(false)
	crashPoint(n.index, "reopened")
	for _, s := range l.surfaces() {
		n.suit(s)
	}
	if changed {
		n.judge()
	}
	return nil
}

// restorable checks the snapshot b as restoreIn would take it, with the operator's acts held off, changing nothing. What
// it passes is checked again as it is taken: the node may change between the two.
func (n *Node) restorable(l *life, b []byte) error {
	n.opmu.Lock()
	defer n.opmu.Unlock()
	dark, err := n.serves(l)
	if err != nil {
		return err
	}
	if err = n.hostRuns(); err != nil {
		return err
	}
	st, err := n.model.stage(l, b, bounded(l, dark), false)
	if err != nil {
		return err
	}
	if n.holdsHost(st.img) {
		return operator.Conflict("snapshot-host-on", errHostRuns)
	}
	return nil
}

// serves is the state held aside at the node's level, unless l is no longer the life the node serves or the node has
// ended.
func (n *Node) serves(l *life) (map[string]darkState, error) {
	n.mu.Lock()
	gone, ended, dark := n.life != l || l.crashed, n.served != nil && n.served.Err() != nil, n.dark
	n.mu.Unlock()
	switch {
	case ended:
		return nil, errors.Join(operator.ErrUnavailable, errShutdown)
	case gone:
		return nil, errors.Join(operator.ErrUnavailable, errCrashed)
	}
	return dark, nil
}

// restoreIn makes the snapshot b the state of the node's machine and of the controllers of l, unless l is no longer
// the life the node serves or the node has ended. It requires opmu held.
func (n *Node) restoreIn(l *life, b []byte) error {
	dark, err := n.serves(l)
	if err != nil {
		return err
	}
	if err = n.hostRuns(); err != nil {
		return err
	}
	crashPoint(n.index, "restoring")
	install := func() (map[string]darkState, error) { return n.model.install(n.index, l, b, bounded(l, dark), false) }
	if e, ok := n.bmc.(*emulatedBMC); ok {
		dark, err = e.restore(n.model, install)
	} else {
		dark, err = install()
	}
	if err != nil {
		return err
	}
	n.mu.Lock()
	n.dark = dark
	n.mu.Unlock()
	n.dropPins()
	n.att.armed.ClearAll()
	return nil
}

func (n *Node) dropPins() {
	for _, p := range n.pins.List() {
		_ = n.pins.Clear(p.Target)
	}
}

// install makes the snapshot b the state of the machine mo holds and of the controllers of l, which serve it, or changes
// nothing. The snapshot names each controller limits bounds, and no other: a controller of l it does not name keeps the
// state it was made with, and the state of one l does not serve is given back, to be held aside. Where the snapshot
// moves the node to another level, what a controller held out of step is fitted to the level's rules: its history of
// rules the level lacks is dropped, and only what it holds in force must fit; of the quantities it saw move, it keeps
// those the level holds a place apart for.
func (mo *model) install(index int, l *life, b []byte, limits map[string]bounds, moving bool) (map[string]darkState,
	error) {
	off := mo.acOff()
	st, err := mo.stage(l, b, limits, moving)
	if err != nil {
		return nil, err
	}
	cs := l.controllers()
	for _, id := range st.ids {
		cs[id].Restoring()
	}
	land := mo.m.Install
	if moving {
		land = mo.m.InstallAtRest // until it has the backends of the machine it replaces
	}
	if err := land(st.img, func() {
		for id, b := range mo.beliefs {
			b.Load(st.states[id])
		}
	}); err != nil {
		return nil, err
	}
	crashPoint(index, "installed")
	for _, s := range st.states {
		mo.raise(s.Top())
	}
	for _, s := range st.aside {
		mo.raise(s.Top())
	}
	for i, id := range st.ids {
		cs[id].Commit(st.prepared[i])
	}
	if !off && mo.acOff() {
		l.hold(true)(controller.ByAC)
	}
	return st.dark, nil
}

// staged is a snapshot install has read and checked, whole, and would land.
type staged struct {
	img      *machine.Image
	states   map[answerer.ID]*belief.State
	aside    map[string]*belief.State
	ids      []string
	prepared []controller.Prepared
	dark     map[string]darkState
}

// stage reads and checks the snapshot b as install would take it, changing nothing.
func (mo *model) stage(l *life, b []byte, limits map[string]bounds, moving bool) (staged, error) {
	cs := l.controllers()
	held := map[string]bool{}
	for id := range limits {
		_, served := cs[id]
		_, believes := mo.beliefs[answerer.ID(id)]
		held[id] = !served || moving && !believes
	}
	m, ds, states, aside, err := readSnapshot(b, limits, mo.beliefs, held)
	if err != nil {
		return staged{}, err
	}
	for id, s := range states {
		if moving {
			mo.beliefs[id].Fit(s)
		}
		if err := mo.beliefs[id].Check(s); err != nil {
			return staged{}, errors.Join(errSnapshot, err)
		}
	}
	for id, s := range aside {
		if _, served := cs[id]; served {
			if s.Pending() {
				return staged{}, errSnapshot // still to land on a controller the level serves without desync
			}
			delete(aside, id)
		}
	}
	img, err := mo.m.Prepare(bytes.NewReader(m))
	if err != nil {
		return staged{}, errors.Join(errSnapshot, err)
	}
	for _, e := range mo.b.Entries() {
		if !img.Holds(machine.Quantity(e.Of)) {
			return staged{}, errSnapshot
		}
	}
	var (
		ids      []string
		prepared []controller.Prepared
		dark     = map[string]darkState{}
	)
	for _, id := range slices.Sorted(maps.Keys(ds)) {
		d := ds[id]
		// A controller's form states no instant of its own: it was saved with the machine. State held aside is stamped
		// again at each install and never shifted, which holds because no controller that can go dark holds pending time.
		d.Saved = img.Saved()
		ds[id] = d
		sim, ok := cs[id]
		if !ok {
			dark[id] = darkState{d: ds[id], lim: limits[id], desync: aside[id]}
			continue
		}
		if moving {
			ds[id] = sim.Fit(ds[id])
		}
		p, err := sim.Prepare(ds[id])
		if err != nil {
			return staged{}, errors.Join(errSnapshot, err)
		}
		ids, prepared = append(ids, id), append(prepared, p)
	}
	return staged{img: img, states: states, aside: aside, ids: ids, prepared: prepared, dark: dark}, nil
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

// updates is the node's firmware updates as the operator reads them: its ledger, which a level move keeps. An
// expectation the ledger cannot take for want of room, or of a digest already held, is a conflict.
type updates struct{ n *Node }

// errNoRefusal is an expectation of a refusal no controller of the node states.
var errNoRefusal = operator.Invalid("no-refusal", errors.New("node: a refusal no controller states"))

// errComponent is a refusal armed for a component no controller it may apply to flashes.
var errComponent = operator.Invalid("no-component",
	errors.New("node: no such component flashed by a controller that takes updates"))

func (u updates) Expect(e controller.Expectation) (int, error) {
	u.n.opmu.Lock()
	defer u.n.opmu.Unlock()
	mo := u.n.model
	switch {
	case !mo.updates():
		return 0, operator.Conflict("no-updates")
	case e.Refuse != "" && !mo.refuses(e.Refuse):
		return 0, errNoRefusal
	}
	id, err := u.n.ledger.Expect(e)
	switch {
	case errors.Is(err, controller.ErrExpectFull):
		err = operator.Conflict("expectations-full", err)
	case errors.Is(err, controller.ErrExpectRepeat):
		err = operator.Conflict("already-expected", err)
	}
	return id, err
}

// Refuse arms the refusal a names, at the node's time. The form must be one a controller that takes updates states, and
// the controller and component, where given, ones of the node's, the component flashed by a controller the refusal may
// apply to: any other is a bad request. A controller that takes no updates, and a node that holds all the refusals it can,
// are conflicts.
func (u updates) Refuse(a controller.Arming) (int, error) {
	u.n.opmu.Lock()
	defer u.n.opmu.Unlock()
	mo := u.n.model
	set, ok := mo.pl.Sets[a.Controller]
	switch {
	case !mo.updates():
		return 0, operator.Conflict("no-updates")
	case a.Controller != "" && !ok:
		return 0, errController
	case ok && set.Capabilities.FirmwareUpdate == nil:
		return 0, operator.Conflict("no-capability")
	case a.Component != "" && !mo.flashes(a.Controller, a.Component):
		return 0, errComponent
	case !mo.refusesAs(a.Controller, a.Form):
		return 0, errNoRefusal
	}
	id, err := u.n.ledger.Refuse(a, u.n.clk.Now())
	if errors.Is(err, controller.ErrArmFull) {
		err = operator.Conflict("arms-full", err)
	}
	return id, err
}

func (u updates) ClearRefuse(id int) error {
	return u.taking(func() error { return notHeld(u.n.ledger.ClearRefuse(id)) })
}

func (u updates) ClearRefuses() error {
	return u.taking(func() error { u.n.ledger.ClearRefuses(); return nil })
}

// Stall arms the stall s names, at the node's time, as Refuse arms a refusal: the controller and component, where given,
// must be the node's, the component flashed by a controller the stall may apply to. A node no controller of which, of
// those it may apply to, runs its updates in phases is a conflict.
func (u updates) Stall(s controller.Stalling) (int, error) {
	u.n.opmu.Lock()
	defer u.n.opmu.Unlock()
	mo := u.n.model
	_, ok := mo.pl.Sets[s.Controller]
	switch {
	case !mo.phased(""):
		return 0, operator.Conflict("no-phases")
	case s.Controller != "" && !ok:
		return 0, errController
	case !mo.phased(s.Controller):
		return 0, operator.Conflict("no-phases")
	case s.Component != "" && !mo.flashes(s.Controller, s.Component):
		return 0, errComponent
	}
	id, err := u.n.ledger.Stall(s, u.n.clk.Now())
	if errors.Is(err, controller.ErrArmFull) {
		err = operator.Conflict("arms-full", err)
	}
	return id, err
}

func (u updates) ClearStall(id int) error {
	return u.phasing(func() error { return notHeld(u.n.ledger.ClearStall(id)) })
}

func (u updates) ClearStalls() error {
	return u.phasing(func() error { u.n.ledger.ClearStalls(); return nil })
}

// phasing is f, on a node one of whose controllers runs its updates in phases; on any other, a conflict.
func (u updates) phasing(f func() error) error {
	u.n.opmu.Lock()
	defer u.n.opmu.Unlock()
	if !u.n.model.phased("") {
		return operator.Conflict("no-phases")
	}
	return f()
}

func (u updates) ClearExpect(id int) error {
	return u.taking(func() error { return notHeld(u.n.ledger.ClearExpect(id)) })
}

func (u updates) ClearExpects() error {
	return u.taking(func() error { u.n.ledger.ClearExpects(); return nil })
}

// taking is f, on a node one of whose controllers takes updates; on any other, a conflict.
func (u updates) taking(f func() error) error {
	u.n.opmu.Lock()
	defer u.n.opmu.Unlock()
	if !u.n.model.updates() {
		return operator.Conflict("no-updates")
	}
	return f()
}

func (u updates) Report() controller.UpdateReport { return u.n.ledger.Report() }
func (u updates) Counts() controller.UpdateCounts { return u.n.ledger.Counts() }

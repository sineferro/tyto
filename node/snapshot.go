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

	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/belief"
	"github.com/sineferro/tyto/internal/jsonwalk"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/operator"
)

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
// restore fails. A body still streaming in, a firmware upload's, is cut, and an answer not read within one guard is too,
// so that a slow client never holds it up; a snapshot the node would refuse is refused before that, and leaves the
// requests under way alone. The operator's acts are held off only while the state is checked and taken. A panic while it
// is taken may leave the machine restored and the controllers not; the crash then restarts them with the state they held.
func (n *Node) restore(b []byte) error {
	n.levelmu.Lock()
	defer n.unlockLevel()
	l := n.lifeNow()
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
		for _, s := range l.loaded() {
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
	dark, err = n.model.install(n.index, l, b, bounded(l, dark), false)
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
	st := staged{img: img, states: states, aside: aside, dark: map[string]darkState{}}
	for _, id := range slices.Sorted(maps.Keys(ds)) {
		d := ds[id]
		// A controller's form states no instant of its own: it was saved with the machine. State held aside is stamped
		// again at each install and never shifted, which holds because no controller that can go dark holds pending time.
		d.Saved = img.Saved()
		sim, ok := cs[id]
		if !ok {
			st.dark[id] = darkState{d: d, lim: limits[id], desync: aside[id]}
			continue
		}
		if moving {
			d = sim.Fit(d)
		}
		p, err := sim.Prepare(d)
		if err != nil {
			return staged{}, errors.Join(errSnapshot, err)
		}
		st.ids, st.prepared = append(st.ids, id), append(st.prepared, p)
	}
	return st, nil
}

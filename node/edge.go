// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"context"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	grammar "github.com/sineferro/roost/platform/signal"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/updraft/device"
	"github.com/sineferro/updraft/edge"
	"github.com/sineferro/updraft/edgeapi"
	"github.com/sineferro/updraft/edgeapi/edgeserver"

	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/operator"
)

// An input is set again only where what the plant says is this far from what the machine has: in degrees, and as a part of
// a flow. Both are invented.
const (
	movedDegrees = 0.2
	movedFlow    = 0.01
)

// plantLink is the machine of a node as a plant sees it over the edge API: what it is given goes in by the operator's own acts,
// and what it draws and gives off is read from its signals. The edge server has one step done at a time.
type plantLink struct {
	n     *Node
	edge  *device.Edge
	cords []string
	// feeds are, by cord, the external feeds that go with it: its own, or all for the cord of a machine whose supplies do not
	// tell its feeds apart.
	feeds    [][]string
	inputs   []string        // the signals that a step gives, sorted
	flows    map[string]bool // those of them that are flows
	circuits int
	act      func(machine.Act) machine.Result

	linked atomic.Bool
	was    edge.Out // what was last told to the plant
}

// linkOf is the link of the node's machine, nil where its hardware does not tell what a plant has to know.
func (n *Node) linkOf() *plantLink {
	mo := n.modelNow()
	if mo == nil || mo.pl.Physics == nil {
		return nil
	}
	d := mo.pl.Physics
	of, err := device.EdgeOf(d)
	if err != nil {
		return nil
	}
	l := &plantLink{n: n, edge: of, circuits: len(d.Coolant), act: n.act, flows: map[string]bool{d.Air.Flow: true}}
	var external []string
	for name, source := range mo.pl.Hardware.Power.Sources {
		if source.External {
			external = append(external, name)
		}
	}
	slices.Sort(external)
	for _, f := range d.Feeds {
		l.cords = append(l.cords, f.Name)
		if f.Name == "" {
			l.feeds = append(l.feeds, external)
		} else {
			l.feeds = append(l.feeds, []string{f.Name})
		}
	}
	for _, c := range d.Coolant {
		l.flows[c.Flow] = true
	}
	for _, signal := range of.Takes() {
		if mo.pl.Hardware.Signals[signal].Input {
			l.inputs = append(l.inputs, signal)
		}
	}
	slices.Sort(l.inputs)
	l.inputs = slices.Compact(l.inputs)
	if (edgeapi.Edge{Mode: edgeapi.Free, Cords: l.cords, Circuits: l.circuits}).Check() != nil {
		return nil
	}
	return l
}

// edgeCalls is the server of the edge calls. It is made when somebody first asks for one, as most nodes never have a plant.
type edgeCalls struct {
	mu     sync.Mutex
	server *edgeserver.Server
	calls  http.Handler
}

func (n *Node) edgeHandler() http.Handler {
	e := &n.edges
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.server == nil {
		var log *slog.Logger
		if n.cfg.Log != nil {
			log = slog.New(slog.NewTextHandler(n.cfg.Log, nil))
		}
		var device edgeserver.Device // left nil where the machine has no edge, not a nil of the link's type
		if n.edge != nil {
			device = n.edge
		}
		e.server = operator.EdgeServer(device, n.base, log)
		e.calls = n.guarded(e.server.Handler(n.admin.Tokens()))
	}
	return e.calls
}

func (e *edgeCalls) Close() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.server != nil {
		e.server.Close()
	}
}

// adminHandler is all that the operator listener serves: the operator API, and the edge beside it.
func (n *Node) adminHandler() http.Handler {
	operated := n.handler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v0/edge" || strings.HasPrefix(r.URL.Path, "/v0/edge/") {
			n.edgeHandler().ServeHTTP(w, r)
			return
		}
		operated.ServeHTTP(w, r)
	})
}

// Edge is what the machine is to a plant.
func (l *plantLink) Edge() edgeapi.Edge {
	return edgeapi.Edge{Run: l.n.run, Mode: edgeapi.Free, Now: l.n.clk.Now(), Scale: l.n.clk.Scale(),
		SetsScale: l.n.hostTime() == nil, Cords: slices.Clone(l.cords), Circuits: l.circuits}
}

// Linked keeps the operator off what the plant says, while there is a driver.
func (l *plantLink) Linked(driver string) { l.linked.Store(driver != "") }

// Step gives the machine what the plant says where that is not what it has, and answers what its last tick told.
func (l *plantLink) Step(_ context.Context, in edgeapi.Step) (edgeapi.Stepped, error) {
	mo := l.n.modelNow()
	if set := l.moved(mo, in.Edge()); len(set.Inputs) > 0 && l.act(set).Outcome != machine.Applied {
		return edgeapi.Stepped{}, edgeapi.Refuse(edgeapi.BadBody, "air, coolant: a value that a signal does not take")
	}
	l.plug(mo, in.Power)
	if in.Scale != nil && *in.Scale != l.n.clk.Scale() && l.n.hostTime() == nil {
		if err := l.n.clk.SetScale(*in.Scale); err != nil {
			return edgeapi.Stepped{}, err
		}
	}
	return edgeapi.Stepped{Now: l.n.clk.Now(), Scale: l.n.clk.Scale(), Mode: edgeapi.Free, Out: l.out(mo, in.Power)}, nil
}

// moved are the inputs that in has otherwise than the machine: a value that is far enough from the one given, and a flow that
// is told no more, which is taken back.
func (l *plantLink) moved(mo *model, in edge.In) machine.SetInputs {
	want := map[string]float64{}
	l.edge.In(in, func(signal string, value float64) { want[signal] = value })
	view := mo.m.View()
	var set machine.SetInputs
	for _, signal := range l.inputs {
		has, given := view.Value(statekey.Input(signal))
		is, told := want[signal]
		if !told {
			if given {
				set.Inputs = append(set.Inputs, machine.SetInput{Quantity: signal})
			}
			continue
		}
		if n, _, ok := grammar.Number(has.Text); given && ok {
			was, by := float64(n)/grammar.Unit, movedDegrees
			if l.flows[signal] {
				by = movedFlow * math.Abs(was)
			}
			// What is exactly so far by the decimals is not further by the rounding of binary.
			if math.Abs(is-was) <= by+1e-9 {
				continue
			}
		}
		text := strconv.FormatFloat(math.Round(is*1e4)/1e4, 'f', -1, 64)
		set.Inputs = append(set.Inputs, machine.SetInput{Quantity: signal, Text: text})
	}
	return set
}

// plug has each feed be as the cord that it goes with. Feeds come back before others are lost, so that power that only changes
// cords does not leave the machine without any.
func (l *plantLink) plug(mo *model, power []bool) {
	want := map[string]bool{}
	for i, feeds := range l.feeds {
		for _, f := range feeds {
			want[f] = power[i]
		}
	}
	names := slices.Sorted(maps.Keys(want))
	dead := mo.m.Dead(names)
	for _, on := range []bool{true, false} {
		for i, f := range names {
			if want[f] == on && dead[i] == on {
				l.act(machine.Feed{Feed: f, On: on})
			}
		}
	}
}

// out is what crosses the edge of the machine by the signals as they stand, those without power included. A dark cord gives
// nothing.
func (l *plantLink) out(mo *model, power []bool) edgeapi.Out {
	now := mo.m.Compared()
	l.was = l.edge.Out(func(signal string) (float64, bool) {
		key := statekey.Quantity(signal)
		text := now.Crosses(key)
		if v, ok := now.Value(key); text == "" && ok && v.Validity == machine.Valid {
			text = v.Text
		}
		n, _, ok := grammar.Number(text)
		return float64(n) / grammar.Unit, ok
	}, power, l.was)
	for i, on := range power {
		if !on {
			l.was.Feeds[i] = 0
		}
	}
	return edgeapi.OutOf(l.was)
}

// keepsOff says whether a is a fact that the plant says while it drives the node.
func (l *plantLink) keepsOff(a machine.Act) bool {
	if l == nil || !l.linked.Load() {
		return false
	}
	given := func(in machine.SetInput) bool { return slices.Contains(l.inputs, in.Quantity) }
	switch a := a.(type) {
	case machine.SetInput:
		return given(a)
	case machine.SetInputs:
		return slices.ContainsFunc(a.Inputs, given)
	case machine.Feed:
		return slices.ContainsFunc(l.feeds, func(of []string) bool { return slices.Contains(of, a.Feed) })
	}
	return false
}

// operatorAct is act for the operator, who may not say what a plant says.
func (n *Node) operatorAct(a machine.Act) machine.Result {
	if n.edge.keepsOff(a) {
		return machine.Result{Outcome: machine.Refused, Constraint: "linked"}
	}
	return n.act(a)
}

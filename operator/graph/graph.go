// SPDX-License-Identifier: BSD-3-Clause

// Package graph answers questions in GraphQL about the machine of a node: what it is made of, its state, and how it is shown.
// It holds the schema alone. Each question is given the machine as it is at one instant, and drops it with the answer.
package graph

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"

	"github.com/sineferro/libhootl/api/gqlguard"
	"github.com/sineferro/tyto/nodeapi/bodies"
	"github.com/sineferro/tyto/operator"
)

// Machine is a node's machine as a question finds it, all of one life and one instant.
type Machine struct {
	operator.Moment
	Structure operator.Structure
	State     []bodies.MachineValue
	// Owner is what a key is of, by the name of a computer or a part, "node" for the whole of it and "" where that is not known.
	Owner func(key string) string
	// Digests and Presentation are of the same life. They are made for a question that asks for them.
	Digests      func() (structure, presentation string)
	Presentation func() operator.MachinePresentation
	// Baseline and Numbers are of the same instant, and made for a question in the same way.
	Baseline func() operator.MachineBaseline
	Numbers  func() []operator.MachineNumber
	// Alarms are of the same instant, by name and without their parts, and made in the same way. AlarmParts are those of the
	// alarm at a place in them, AlarmWorsens what has a worse health while it stands by a key, "" for nothing, and AlarmSets what
	// it sets meanwhile. AlarmLog is what logs tell of alarms.
	Alarms       func() []bodies.Alarm
	AlarmParts   func(alarm int) []bodies.AlarmPart
	AlarmWorsens func(alarm int, key string) string
	AlarmSets    func(alarm int, key string) []operator.AlarmPlace
	AlarmLog     func() []operator.AlarmEntry
}

// parsed is the schema. The first question of the process makes it, and it knows nothing of any node.
var parsed = sync.OnceValue(func() *gqlguard.Schema { return gqlguard.New(Schema(), &root{}, maxAnswer) })

// maxAnswer is about how many bytes an answer may have.
const maxAnswer = 2 << 20

// Ask answers a question about m. operation is the one to answer of several, "" for the only one. Its errors are
// those of gqlguard, but that a fault goes on as the panic that it was.
func Ask(ctx context.Context, m Machine, text, operation string, variables map[string]any) (json.RawMessage, error) {
	data, err := parsed().Ask(ctx, func(b *gqlguard.Budget) any { return about(m, b) }, text, operation, variables)
	if f, is := errors.AsType[gqlguard.Fault](err); is {
		panic(f.Of)
	}
	return data, err
}

// question is one that is being answered.
type question struct {
	Machine
	*gqlguard.Budget

	computers, controllers, components, sources, signals func() map[string][]int // each by its own name
	wired, relayed, bodied                               func() map[string][]int // by computer, the one before and part
	children, carried, links, fed                        func() map[string][]int // by parent, by board and by part twice
	given                                                func() map[string][]int // signals, by owner
	keys                                                 func() map[string][]int // where in the state a key is
	owned                                                func() map[string][]int // by owner, where in the state its keys are
	signalOf                                             func() map[string]int   // by key
	shown                                                func() *shown
	baseline                                             func() operator.MachineBaseline
	numbers                                              func() *numbers
	alarms                                               func() *alarms
	logged                                               func() *logged
}

// alarms are those of the machine, and the ways to their parts once one was looked for.
type alarms struct {
	all    []bodies.Alarm
	named  map[string][]int
	parts  func(alarm int) []alarmPart
	ofKeys func() *alarmParts
}

// alarmParts are the parts of every alarm, by what their keys are of, and what has a worse health by them.
type alarmParts struct {
	all               []alarmPart
	byOwner, bySignal map[string][]int
}

func (q *question) waysToAlarms() *alarms {
	a := &alarms{all: q.Alarms()}
	a.named = by(a.all, func(x *bodies.Alarm) string { return x.Name })
	made := make([][]alarmPart, len(a.all))
	a.parts = func(i int) []alarmPart {
		if made[i] == nil {
			for _, is := range q.AlarmParts(i) {
				made[i] = append(made[i], alarmPart{q, i, is})
			}
		}
		return made[i]
	}
	a.ofKeys = sync.OnceValue(func() *alarmParts {
		p := &alarmParts{}
		for i := range a.all {
			parts := a.parts(i)
			if !q.Visit(1 + len(parts)) { // each was looked through
				break
			}
			p.all = append(p.all, parts...)
		}
		p.byOwner = map[string][]int{}
		for i := range p.all {
			x := &p.all[i]
			p.byOwner[x.is.Owner] = append(p.byOwner[x.is.Owner], i)
			if worse := x.worsens(); worse != "" && worse != x.is.Owner {
				p.byOwner[worse] = append(p.byOwner[worse], i)
			}
		}
		p.bySignal = by(p.all, func(x *alarmPart) string { return x.signal() })
		return p
	})
	return a
}

// logged are the entries that tell of alarms, by the alarm and its key.
type logged struct {
	all    []operator.AlarmEntry
	byPart map[[2]string][]int
}

func waysToLogged(all []operator.AlarmEntry) *logged {
	l := &logged{all: all, byPart: map[[2]string][]int{}}
	for i := range all {
		of := [2]string{all[i].Alarm, all[i].Key}
		l.byPart[of] = append(l.byPart[of], i)
	}
	return l
}

// numbers are those of the hardware, by what has each and by the keys of the state.
type numbers struct {
	all            []operator.MachineNumber
	byOwner, byKey map[string][]int // the first by the kind of the owner before its name, as a controller and a part may have one
}

func waysTo(all []operator.MachineNumber) *numbers {
	n := &numbers{all: all, byKey: map[string][]int{}}
	n.byOwner = by(all, func(x *operator.MachineNumber) string { return x.OwnerKind + " " + x.Owner })
	for i := range all {
		for _, key := range all[i].Keys {
			n.byKey[key] = append(n.byKey[key], i)
		}
	}
	return n
}

// shown is the presentation, and the ways through it.
type shown struct {
	functions                                []function
	at                                       map[at]int
	ofComputer, ofComponent                  map[string][]int
	places                                   []operator.RedfishPlace
	placeByController, placeByOwner, placeBy map[string][]int // the last by key
	sensors                                  []operator.IPMISensor
	sensorByController, sensorByOwner        map[string][]int
	sensorBy                                 map[string][]int // by key
}

// at is where a PCI function is.
type at struct{ computer, address string }

// by is where in rows those of each name are.
func by[A any](rows []A, name func(*A) string) map[string][]int {
	all := map[string][]int{}
	for i := range rows {
		n := name(&rows[i])
		all[n] = append(all[n], i)
	}
	return all
}

func lazily[A any](rows []A, name func(*A) string) func() map[string][]int {
	return sync.OnceValue(func() map[string][]int { return by(rows, name) })
}

func about(m Machine, b *gqlguard.Budget) *question {
	s := &m.Structure
	q := &question{Machine: m, Budget: b,
		computers:   lazily(s.Computers, func(c *operator.StructureComputer) string { return c.Computer }),
		controllers: lazily(s.Controllers, func(c *operator.StructureController) string { return c.Controller }),
		components:  lazily(s.Components, func(c *operator.StructureComponent) string { return c.Component }),
		sources:     lazily(s.Power, func(c *operator.StructureSource) string { return c.Source }),
		signals:     lazily(s.Signals, func(c *operator.StructureSignal) string { return c.Signal }),
		wired:       lazily(s.Controllers, func(c *operator.StructureController) string { return c.Computer }),
		relayed:     lazily(s.Controllers, func(c *operator.StructureController) string { return c.From }),
		children:    lazily(s.Components, func(c *operator.StructureComponent) string { return c.Parent }),
		carried:     lazily(s.Components, func(c *operator.StructureComponent) string { return c.Board }),
		given:       lazily(s.Signals, func(c *operator.StructureSignal) string { return c.Owner }),
		fed: sync.OnceValue(func() map[string][]int {
			all := map[string][]int{}
			for i := range s.Power {
				for _, part := range s.Power[i].Feeds {
					all[part] = append(all[part], i)
				}
			}
			return all
		}),
		links: lazily(s.Links, func(l *operator.StructureLink) string { return l.Component }),
		keys:  lazily(m.State, func(v *bodies.MachineValue) string { return v.Key }),
		owned: lazily(m.State, func(v *bodies.MachineValue) string { return m.Owner(v.Key) }),
		signalOf: sync.OnceValue(func() map[string]int {
			all := make(map[string]int, 2*len(s.Signals))
			for i := range s.Signals {
				for _, key := range keysOf(s.Signals[i].Signal) {
					all[key] = i
				}
			}
			return all
		}),
		shown:    sync.OnceValue(func() *shown { return ways(m.Presentation()) }),
		baseline: sync.OnceValue(m.Baseline),
		numbers:  sync.OnceValue(func() *numbers { return waysTo(m.Numbers()) }),
		bodied:   lazily(s.Controllers, func(c *operator.StructureController) string { return c.Component }),
	}
	q.alarms = sync.OnceValue(q.waysToAlarms)
	q.logged = sync.OnceValue(func() *logged { return waysToLogged(m.AlarmLog()) })
	return q
}

func ways(p operator.MachinePresentation) *shown {
	s := &shown{at: map[at]int{}, places: p.Redfish, sensors: p.IPMI}
	for _, l := range p.PCI {
		for i := range l.Functions {
			s.at[at{l.Computer, l.Functions[i].Address}] = len(s.functions)
			s.functions = append(s.functions, function{computer: l.Computer, is: &l.Functions[i]})
		}
	}
	s.ofComputer = by(s.functions, func(f *function) string { return f.computer })
	s.ofComponent = by(s.functions, func(f *function) string { return f.is.Component })
	s.placeByController = by(s.places, func(p *operator.RedfishPlace) string { return p.Controller })
	s.placeByOwner = by(s.places, func(p *operator.RedfishPlace) string { return p.Owner })
	s.placeBy = by(s.places, func(p *operator.RedfishPlace) string { return p.Key })
	s.sensorByController = by(s.sensors, func(p *operator.IPMISensor) string { return p.Controller })
	s.sensorByOwner = by(s.sensors, func(p *operator.IPMISensor) string { return p.Owner })
	s.sensorBy = by(s.sensors, func(p *operator.IPMISensor) string { return p.Key })
	return s
}

// maybe is text of what may not be known.
func (q *question) maybe(s string) *string {
	if s == "" {
		return nil
	}
	return new(q.Text(s))
}

// one is the row of a name, nil where there is none.
func one[A any](q *question, all map[string][]int, name string, as func(int) *A) *A {
	is := all[name]
	if len(is) == 0 || !q.Visit(1) {
		return nil
	}
	return as(is[0])
}

// list is the rows at those places. It is counted before any of it is made.
func list[A any](q *question, all []int, as func(int) *A) []*A {
	if !q.Visit(len(all)) {
		return nil
	}
	are := make([]*A, len(all))
	for i, a := range all {
		are[i] = as(a)
	}
	return are
}

// some is the rows from 0 to n that keep takes, or all without one. Those that it leaves out were looked at, and count.
func some[A any](q *question, n int, keep func(int) bool, as func(int) *A) []*A {
	if !q.Visit(n) {
		return nil
	}
	are := []*A{}
	for i := range n {
		if keep == nil || keep(i) {
			are = append(are, as(i))
		}
	}
	return are
}

func (q *question) texts(all []string) []string {
	if !q.Visit(len(all)) {
		return nil
	}
	for _, s := range all {
		q.Text(s)
	}
	return slices.Concat([]string{}, all)
}

// SPDX-License-Identifier: BSD-3-Clause

package graph

import (
	"context"
	"slices"

	"github.com/sineferro/libhootl/api/gqlguard"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/nodeapi/bodies"
	"github.com/sineferro/tyto/operator"
)

// The types of the schema, each a row of the plain calls and the question that came by it. Their methods are its fields.
type (
	root   struct{}
	whole  struct{ q *question }
	owner  struct{ is any }
	owning struct { // a computer or a part
		q    *question
		name string
	}
	computer  struct{ owning }
	component struct {
		owning
		is *operator.StructureComponent
	}
	controller struct {
		q  *question
		is *operator.StructureController
	}
	choice struct {
		of *component
		is *operator.StructureChoice
	}
	link struct {
		q  *question
		is *operator.StructureLink
	}
	source struct {
		q  *question
		is *operator.StructureSource
	}
	signal struct {
		q  *question
		is *operator.StructureSignal
	}
	function struct {
		q        *question
		computer string
		is       *operator.PCIFunction
	}
	value struct {
		q  *question
		is *bodies.MachineValue
	}
	keyed struct { // what shows a key
		q              *question
		by, key, whose string
	}
	place struct {
		keyed
		is *operator.RedfishPlace
	}
	sensor struct {
		keyed
		is *operator.IPMISensor
	}
	number struct {
		q  *question
		is *operator.MachineNumber
	}
	numberPlace struct {
		of *number
		is *operator.NumberPlace
	}
)

func (q *question) computer(i int) *computer {
	return &computer{owning{q, q.Structure.Computers[i].Computer}}
}
func (q *question) controller(i int) *controller { return &controller{q, &q.Structure.Controllers[i]} }
func (q *question) component(i int) *component {
	is := &q.Structure.Components[i]
	return &component{owning{q, is.Component}, is}
}
func (q *question) link(i int) *link     { return &link{q, &q.Structure.Links[i]} }
func (q *question) source(i int) *source { return &source{q, &q.Structure.Power[i]} }
func (q *question) signal(i int) *signal { return &signal{q, &q.Structure.Signals[i]} }
func (q *question) value(i int) *value   { return &value{q, &q.State[i]} }
func (q *question) number(i int) *number { return &number{q, &q.numbers().all[i]} }
func (q *question) function(i int) *function {
	f := q.shown().functions[i]
	f.q = q
	return &f
}
func (q *question) place(i int) *place {
	is := &q.shown().places[i]
	return &place{keyed{q, is.Controller, is.Key, is.Owner}, is}
}
func (q *question) sensor(i int) *sensor {
	is := &q.shown().sensors[i]
	return &sensor{keyed{q, is.Controller, is.Key, is.Owner}, is}
}

// owner is the computer, the part or the machine of a name, nil for "".
func (q *question) owner(name string) *owner {
	if c := one(q, q.components(), name, q.component); c != nil {
		return &owner{c}
	}
	if c := one(q, q.computers(), name, q.computer); c != nil {
		return &owner{c}
	}
	if name == statekey.Unit && q.Visit(1) {
		return &owner{&whole{q}}
	}
	return nil
}

func (o *owner) ToComputer() (*computer, bool)   { is, ok := o.is.(*computer); return is, ok }
func (o *owner) ToComponent() (*component, bool) { is, ok := o.is.(*component); return is, ok }
func (o *owner) ToController() (*controller, bool) {
	is, ok := o.is.(*controller)
	return is, ok
}
func (o *owner) ToMachine() (*whole, bool) { is, ok := o.is.(*whole); return is, ok }

// keysOf are the keys of a signal: its own, and that of what it was given from outside.
func keysOf(signal string) [2]string {
	return [2]string{statekey.Quantity(signal).String(), statekey.Input(signal).String()}
}

type (
	named  struct{ Name string }
	ofKind struct{ Kind *string }
	ofKeys struct{ Keys *[]string }
)

// held is the values of those keys that the machine holds and that are of owner, or of any for "".
func (q *question) held(keys []string, owner string) []*value {
	if !q.Visit(len(keys)) {
		return nil
	}
	all := []*value{}
	for _, key := range keys {
		if i := q.keys()[key]; len(i) > 0 && (owner == "" || q.Owner(key) == owner) {
			all = append(all, q.value(i[0]))
		}
	}
	return all
}

func (*root) Machine(ctx context.Context) *whole {
	q := gqlguard.About[*question](ctx)
	q.Visit(1)
	return &whole{q}
}

func (m *whole) StructureDigest() string    { structure, _ := m.q.Digests(); return structure }
func (m *whole) PresentationDigest() string { _, presentation := m.q.Digests(); return presentation }
func (m *whole) Computers() []*computer {
	return some(m.q, len(m.q.Structure.Computers), nil, m.q.computer)
}
func (m *whole) Computer(a named) *computer {
	return one(m.q, m.q.computers(), a.Name, m.q.computer)
}
func (m *whole) Controllers() []*controller {
	return some(m.q, len(m.q.Structure.Controllers), nil, m.q.controller)
}
func (m *whole) Controller(a named) *controller {
	return one(m.q, m.q.controllers(), a.Name, m.q.controller)
}
func (m *whole) Components(a ofKind) []*component {
	all := m.q.Structure.Components
	return some(m.q, len(all), func(i int) bool { return a.Kind == nil || all[i].Kind == *a.Kind }, m.q.component)
}
func (m *whole) Component(a named) *component {
	return one(m.q, m.q.components(), a.Name, m.q.component)
}
func (m *whole) Links() []*link         { return some(m.q, len(m.q.Structure.Links), nil, m.q.link) }
func (m *whole) Power() []*source       { return some(m.q, len(m.q.Structure.Power), nil, m.q.source) }
func (m *whole) Source(a named) *source { return one(m.q, m.q.sources(), a.Name, m.q.source) }
func (m *whole) Signal(a named) *signal { return one(m.q, m.q.signals(), a.Name, m.q.signal) }
func (m *whole) Signals(a ofKind) []*signal {
	all := m.q.Structure.Signals
	return some(m.q, len(all), func(i int) bool { return a.Kind == nil || all[i].Kind == *a.Kind }, m.q.signal)
}
func (m *whole) Functions() []*function {
	return some(m.q, len(m.q.shown().functions), nil, m.q.function)
}
func (m *whole) Redfish(a struct {
	Path *string
	Keys *[]string
}) []*place {
	all := m.q.shown().places
	if a.Keys != nil && !m.q.Visit(len(*a.Keys)) {
		return nil
	}
	is := among(a.Keys)
	return some(m.q, len(all), func(i int) bool { return (a.Path == nil || all[i].Path == *a.Path) && is(all[i].Key) }, m.q.place)
}
func (m *whole) Ipmi(a ofKeys) []*sensor {
	all := m.q.shown().sensors
	if a.Keys != nil && !m.q.Visit(len(*a.Keys)) {
		return nil
	}
	is := among(a.Keys)
	return some(m.q, len(all), func(i int) bool { return is(all[i].Key) }, m.q.sensor)
}
func (m *whole) BaselineFrozen() bool { return m.q.baseline().Frozen }
func (m *whole) Numbers(a struct{ Changed *bool }) []*number {
	all := m.q.numbers().all
	return some(m.q, len(all), func(i int) bool { return a.Changed == nil || all[i].Changed() == *a.Changed }, m.q.number)
}
func (m *whole) Number(a struct{ Key string }) *number {
	return one(m.q, m.q.numbers().byKey, a.Key, m.q.number)
}
func (m *whole) State(a ofKeys) []*value {
	if a.Keys != nil {
		return m.q.held(*a.Keys, "")
	}
	return some(m.q, len(m.q.State), nil, m.q.value)
}

// among says whether a key is one of keys, as every key is of nil.
func among(keys *[]string) func(string) bool {
	if keys == nil {
		return func(string) bool { return true }
	}
	all := make(map[string]bool, len(*keys))
	for _, key := range *keys {
		all[key] = true
	}
	return func(key string) bool { return all[key] }
}

func (o owning) Children() []*component { return list(o.q, o.q.children()[o.name], o.q.component) }
func (o owning) Signals() []*signal     { return list(o.q, o.q.given()[o.name], o.q.signal) }
func (o owning) Redfish() []*place      { return list(o.q, o.q.shown().placeByOwner[o.name], o.q.place) }
func (o owning) Ipmi() []*sensor        { return list(o.q, o.q.shown().sensorByOwner[o.name], o.q.sensor) }
func (o owning) State(a ofKeys) []*value {
	if a.Keys != nil {
		return o.q.held(*a.Keys, o.name)
	}
	return list(o.q, o.q.owned()[o.name], o.q.value)
}

func (c *computer) Computer() string           { return c.q.Text(c.name) }
func (c *computer) Controllers() []*controller { return list(c.q, c.q.wired()[c.name], c.q.controller) }
func (c *computer) Numbers() []*number         { return c.q.numbersOf(operator.OwnedByComputer, c.name) }
func (c *computer) Functions() []*function {
	return list(c.q, c.q.shown().ofComputer[c.name], c.q.function)
}

func (c *controller) Controller() string { return c.q.Text(c.is.Controller) }
func (c *controller) Component() *component {
	return one(c.q, c.q.components(), c.is.Component, c.q.component)
}
func (c *controller) Numbers() []*number {
	return c.q.numbersOf(operator.OwnedByController, c.is.Controller)
}
func (c *controller) Computer() *computer {
	return one(c.q, c.q.computers(), c.is.Computer, c.q.computer)
}
func (c *controller) From() *controller {
	return one(c.q, c.q.controllers(), c.is.From, c.q.controller)
}
func (c *controller) Relays() []*controller {
	return list(c.q, c.q.relayed()[c.is.Controller], c.q.controller)
}
func (c *controller) Redfish() []*place {
	return list(c.q, c.q.shown().placeByController[c.is.Controller], c.q.place)
}
func (c *controller) Ipmi() []*sensor {
	return list(c.q, c.q.shown().sensorByController[c.is.Controller], c.q.sensor)
}

func (c *component) Component() string  { return c.q.Text(c.name) }
func (c *component) Kind() string       { return c.q.Text(c.is.Kind) }
func (c *component) Class() *string     { return c.q.maybe(c.is.Class) }
func (c *component) Board() *component  { return one(c.q, c.q.components(), c.is.Board, c.q.component) }
func (c *component) Parent() *owner     { return c.q.owner(c.is.Parent) }
func (c *component) Replaced() bool     { return slices.Contains(c.q.baseline().Replaced, c.name) }
func (c *component) Numbers() []*number { return c.q.numbersOf(operator.OwnedByPart, c.name) }
func (c *component) Controllers() []*controller {
	return list(c.q, c.q.bodied()[c.name], c.q.controller)
}
func (c *component) Firmware() []string    { return c.q.texts(c.is.Firmware) }
func (c *component) Carries() []*component { return list(c.q, c.q.carried()[c.name], c.q.component) }
func (c *component) Choices() []*choice {
	return some(c.q, len(c.is.Choices), nil, func(i int) *choice { return &choice{c, &c.is.Choices[i]} })
}
func (c *component) Link() *link      { return one(c.q, c.q.links(), c.name, c.q.link) }
func (c *component) FedBy() []*source { return list(c.q, c.q.fed()[c.name], c.q.source) }
func (c *component) Functions() []*function {
	return list(c.q, c.q.shown().ofComponent[c.name], c.q.function)
}

func (c *choice) Choice() string   { return c.of.q.Text(c.is.Choice) }
func (c *choice) Values() []string { return c.of.q.texts(c.is.Values) }
func (c *choice) Component() *component {
	c.of.q.Visit(1)
	return c.of
}

func (l *link) Component() *component {
	return one(l.q, l.q.components(), l.is.Component, l.q.component)
}
func (l *link) Width() int32 { return int32(l.is.Width) } //nolint:gosec // the hardware file bounds it

func (s *source) Source() string { return s.q.Text(s.is.Source) }
func (s *source) External() bool { return s.is.External }
func (s *source) Feeds() []*component {
	return some(s.q, len(s.is.Feeds), nil, func(i int) *component {
		return s.q.component(s.q.components()[s.is.Feeds[i]][0])
	})
}

func (s *signal) Signal() string  { return s.q.Text(s.is.Signal) }
func (s *signal) Kind() *string   { return s.q.maybe(s.is.Kind) }
func (s *signal) Input() bool     { return s.is.Input }
func (s *signal) Owner() *owner   { return s.q.owner(s.is.Owner) }
func (s *signal) State() []*value { keys := keysOf(s.is.Signal); return s.q.held(keys[:], "") }
func (s *signal) Redfish() []*place {
	keys := keysOf(s.is.Signal)
	return list(s.q, slices.Concat(s.q.shown().placeBy[keys[0]], s.q.shown().placeBy[keys[1]]), s.q.place)
}
func (s *signal) Ipmi() []*sensor {
	keys := keysOf(s.is.Signal)
	return list(s.q, slices.Concat(s.q.shown().sensorBy[keys[0]], s.q.shown().sensorBy[keys[1]]), s.q.sensor)
}

func (f *function) Address() string     { return f.q.Text(f.is.Address) }
func (f *function) Computer() *computer { return one(f.q, f.q.computers(), f.computer, f.q.computer) }
func (f *function) Component() *component {
	return one(f.q, f.q.components(), f.is.Component, f.q.component)
}
func (f *function) Parent() *function {
	i, is := f.q.shown().at[at{f.computer, f.is.Parent}]
	if !is || !f.q.Visit(1) {
		return nil
	}
	return f.q.function(i)
}
func (f *function) Root() *string { return f.q.maybe(f.is.Root) }
func (f *function) Bus() *string  { return f.q.maybe(f.is.Bus) }
func (f *function) Class() string { return f.q.Text(f.is.Class) }
func (f *function) Id() string    { return f.q.Text(f.is.ID) } //nolint:staticcheck // the library looks for the name so
func (f *function) Behind() []*function {
	return some(f.q, len(f.is.Behind), nil, func(i int) *function {
		return f.q.function(f.q.shown().at[at{f.computer, f.is.Behind[i]}])
	})
}

func (q *question) signalAt(key string) *signal {
	i, is := q.signalOf()[key]
	if !is || !q.Visit(1) {
		return nil
	}
	return q.signal(i)
}

func (v *value) Key() string { return v.q.Text(v.is.Key) }
func (v *value) Value() *string {
	if v.is.Value == nil {
		return nil
	}
	return new(v.q.Text(*v.is.Value))
}
func (v *value) Validity() *string { return v.q.maybe(v.is.Validity) }
func (v *value) Owner() *owner     { return v.q.owner(v.q.Owner(v.is.Key)) }
func (v *value) Signal() *signal   { return v.q.signalAt(v.is.Key) }
func (v *value) Redfish() []*place { return list(v.q, v.q.shown().placeBy[v.is.Key], v.q.place) }
func (v *value) Number() *number   { return one(v.q, v.q.numbers().byKey, v.is.Key, v.q.number) }
func (v *value) Ipmi() []*sensor   { return list(v.q, v.q.shown().sensorBy[v.is.Key], v.q.sensor) }

func (k keyed) Controller() *controller {
	return one(k.q, k.q.controllers(), k.by, k.q.controller)
}
func (k keyed) Key() string     { return k.q.Text(k.key) }
func (k keyed) Owner() *owner   { return k.q.owner(k.whose) }
func (k keyed) Signal() *signal { return k.q.signalAt(k.key) }
func (k keyed) State() *value   { return one(k.q, k.q.keys(), k.key, k.q.value) }

func (p *place) Path() string    { return p.q.Text(p.is.Path) }
func (p *place) Pointer() string { return p.q.Text(p.is.Pointer) }

func (s *sensor) Sensor() int32 { return int32(s.is.Sensor) } //nolint:gosec // it is a byte
func (s *sensor) Lun() int32    { return int32(s.is.LUN) }    //nolint:gosec // it is two bits
func (s *sensor) Name() *string { return s.q.maybe(s.is.Name) }

// numbersOf are the numbers that what is of this kind and name has.
func (q *question) numbersOf(kind, name string) []*number {
	return list(q, q.numbers().byOwner[kind+" "+name], q.number)
}

func (n *number) Name() string  { return n.q.Text(n.is.Name) }
func (n *number) Value() string { return n.q.Text(n.is.Value) }
func (n *number) Baseline() *string {
	if n.is.Baseline == nil {
		return nil
	}
	return new(n.q.Text(*n.is.Baseline))
}
func (n *number) Replaced() bool  { return n.is.Replaced }
func (n *number) Waiting() bool   { return n.is.Waiting }
func (n *number) Keys() []string  { return n.q.texts(n.is.Keys) }
func (n *number) State() []*value { return n.q.held(n.is.Keys, "") }
func (n *number) Owner() *owner {
	if n.is.OwnerKind != operator.OwnedByController {
		return n.q.owner(n.is.Owner)
	}
	if c := one(n.q, n.q.controllers(), n.is.Owner, n.q.controller); c != nil {
		return &owner{c}
	}
	return nil
}
func (n *number) Places() []*numberPlace {
	return some(n.q, len(n.is.Places), nil, func(i int) *numberPlace { return &numberPlace{n, &n.is.Places[i]} })
}

func (p *numberPlace) Path() string    { return p.of.q.Text(p.is.Path) }
func (p *numberPlace) Pointer() string { return p.of.q.Text(p.is.Pointer) }
func (p *numberPlace) Name() *string   { return p.of.q.maybe(p.is.Name) }
func (p *numberPlace) Number() *number {
	p.of.q.Visit(1)
	return p.of
}

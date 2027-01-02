// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"math"
	"slices"
	"time"

	"github.com/sineferro/roost/platform/physics"
	grammar "github.com/sineferro/roost/platform/signal"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine/signal"
	"github.com/sineferro/updraft/device"
	"github.com/sineferro/updraft/inside"
)

// metal is what the machine is made of, by the physics of its hardware: what its parts draw, and how warm they are. At each tick
// it goes on by the second before, with the readings and the power that the tick before and what came since left, and then tells
// the signals that go by it. The writer owns it.
type metal struct {
	dev                    *device.Device
	parts, movers, sources []thing
	reads                  []measure
	at                     map[string]int          // the place in reads of each signal
	tells                  []int                   // the signals told, by their places
	edge                   []int                   // the places in tells of what crosses the edge of the machine
	fouls                  map[string]statekey.Key // of a part, where somebody says how dirty it is
	sensors                []int                   // of each part, then each supply, its temperature by place in tells, or -1
	curved                 []int                   // the movers that a curve drives, by their places in movers

	warmth
	last  known // what the last step went by or, while the start stands, what the machine started with
	still bool  // whether the last step left every temperature as it was, as another with the same would
}

// warmth is what of the metal goes into a snapshot.
type warmth struct {
	bodies inside.State
	told   []signal.Told // by the places in tells
	// stands says that nothing the metal goes by has changed since the start, so that no step is taken and the signals read what
	// they started with.
	stands bool
	beyond uint64 // how many steps came to temperatures for which the equations are not meant
}

// thing is a part of the machine that draws, moves or supplies power.
type thing struct {
	name   string
	absent statekey.Key
	while  statekey.Key // the region that has to be on, "" for one that needs no more than AC
	feed   string       // the one that a supply hangs on, "" for what is no supply
}

// measure is a signal that the metal goes by.
type measure struct {
	signal int
	input  statekey.Key // where a value from outside is, "" for a signal that takes none
	swing  float64      // the most that draws move it by
	unread float64      // what it is taken for where it has no reading to go by
}

// known is all that a step goes by.
type known struct {
	readings []float64
	given    []bool // whether the reading is from outside
	on       device.On
}

func (k known) same(o known) bool {
	return slices.Equal(k.readings, o.readings) && slices.Equal(k.given, o.given) && k.powered(o)
}

// powered says whether the same things have power.
func (k known) powered(o known) bool {
	return slices.Equal(k.on.Parts, o.on.Parts) && slices.Equal(k.on.Movers, o.on.Movers) &&
		slices.Equal(k.on.Supplies, o.on.Supplies)
}

// deviceOf is the device of a hardware's physics, nil where it has none. A block that names no signal is passed over: the
// machine could neither hear nor tell of what it worked out, which is for who simulates the machine from outside.
func deviceOf(d *physics.Device) (*device.Device, error) {
	if d == nil || d.Silent {
		return nil, nil //nolint:nilnil // most machines have none
	}
	return device.New(d)
}

// metals plans the metal over the signals and their limits, whose graph is compiled.
func (m *Core) metals(dev *device.Device) {
	c := &metal{dev: dev, at: map[string]int{}, fouls: map[string]statekey.Key{}}
	thingOf := func(name, while, feed string) thing {
		own := statekey.Region(name, statekey.PowerRegion)
		if _, owned := m.pl.owner[own]; while == "" && owned {
			while = own.String()
		}
		return thing{name, statekey.Faulted(name, statekey.FaultAbsent), statekey.Key(while), feed}
	}
	names, while := dev.Parts()
	for i, p := range names {
		c.parts = append(c.parts, thingOf(p, while[i], ""))
	}
	for part, id := range dev.Fouls() {
		c.fouls[part] = statekey.Input(id)
	}
	names, while = dev.Movers()
	for i, p := range names {
		c.movers = append(c.movers, thingOf(p, while[i], ""))
	}
	names, feeds := dev.Supplies()
	for i, p := range names {
		c.sources = append(c.sources, thingOf(p, "", feeds[i]))
	}
	// Which movers no signal tells a speed, and a curve drives instead: what the device is told says so.
	none := func(things []thing) []bool { return make([]bool, len(things)) }
	off := device.On{Parts: none(c.parts), Movers: none(c.movers), Supplies: none(c.sources)}
	for i, speed := range dev.Input(off, func(string) float64 { return 0 }, func(string) bool { return false }).Speed {
		if speed == inside.ByCurve {
			c.curved = append(c.curved, i)
		}
	}
	for i, id := range dev.Reads() {
		at := m.sig.ix[id]
		c.at[id] = i
		from, _, _ := grammar.Number(m.hw.Signals[id].From) // of an input, always one
		c.reads = append(c.reads, measure{signal: at, input: m.sig.plans[at].given,
			swing: float64(m.sig.graph.Swing(at)) / grammar.Unit, unread: float64(from) / grammar.Unit})
	}
	told := dev.Tells()
	m.samples.of.Told = make(map[int]*signal.Told, len(told))
	c.told = make([]signal.Told, len(told))
	edge := dev.Edge()
	for i, id := range told {
		c.tells = append(c.tells, m.sig.ix[id])
		if edge[i] {
			c.edge = append(c.edge, i)
		}
	}
	for _, id := range dev.Sensors() {
		c.sensors = append(c.sensors, slices.Index(told, id))
	}
	m.metal = c
}

// known is what tx has of all that a step goes by. Where a tick follows another, what is in and on is as it was.
func (m *Core) known(tx *txn) known {
	c := m.metal
	k := known{readings: make([]float64, len(c.reads)), given: make([]bool, len(c.reads)), on: c.last.on}
	for i := range c.reads {
		k.readings[i], k.given[i] = m.measured(tx, &c.reads[i])
	}
	if tx.again {
		return k
	}
	is := func(things []thing) []bool {
		on := make([]bool, len(things))
		for i := range things {
			_, out := tx.get(things[i].absent)
			on[i] = !out && m.hasPower(tx, &things[i])
		}
		return on
	}
	k.on = device.On{Parts: is(c.parts), Supplies: is(c.sources), Movers: is(c.movers)}
	var dead []string // the supplies that give nothing
	for i := range c.sources {
		if k.on.Supplies[i] = k.on.Supplies[i] && m.whole(tx, c.sources[i].name); !k.on.Supplies[i] {
			dead = append(dead, c.sources[i].name)
		}
	}
	for i := range c.movers {
		k.on.Movers[i] = k.on.Movers[i] && m.whole(tx, c.movers[i].name) && !m.unfed(dead, c.movers[i].name)
	}
	return k
}

// measured is what r reads in tx, and whether that is from outside. A signal that cannot be sampled, as without AC, is taken for
// what it is told, as the air is there also when nothing measures it. One that is told nothing is as it was, and an input what it
// starts at.
func (m *Core) measured(tx *txn, r *measure) (reading float64, given bool) {
	told, given := m.outside(tx, r)
	v, _ := tx.slot(r.signal)
	if v.Validity != Valid && given {
		return told, true
	}
	n, _, ok := grammar.Number(v.Text)
	if !ok || v.Validity != Valid && r.input != "" {
		return r.unread, given
	}
	return float64(n) / grammar.Unit, given
}

// outside is what somebody outside has r read, and whether anybody does: one who holds it before one who gives it.
func (m *Core) outside(tx *txn, r *measure) (float64, bool) {
	v, is := tx.slot(len(m.sig.order) + r.signal)
	if !is && r.input != "" {
		v, is = tx.get(r.input)
	}
	n, _, ok := grammar.Number(v.Text)
	return float64(n) / grammar.Unit, is && ok
}

// hasPower says whether t, which is in, has the power that it needs.
func (m *Core) hasPower(tx *txn, t *thing) bool {
	if t.while != "" {
		return lit(tx.text(t.while))
	}
	return tx.text(statekey.UnitPower) != statekey.ACOff && !m.unfed(tx.lostFeeds, t.name)
}

// whole says whether nobody gave part a critical condition. That a limit has made its health critical ends no fan, or one that
// slowed down could never turn again.
func (m *Core) whole(tx *txn, part string) bool {
	return tx.text(tx.alarms.given(part)) != statekey.HealthCritical
}

// input is k as the device is told it.
func (c *metal) input(k known) inside.Input {
	return c.dev.Input(k.on, func(id string) float64 { return k.readings[c.at[id]] },
		func(id string) bool { return k.given[c.at[id]] })
}

// startsWith is the text that the signal at place i starts with, "" for none. What one without power last showed is not what now
// crosses the edge of the machine.
func (m *Core) startsWith(i int) string {
	v, _ := m.head.slot(i)
	if v.Validity == Unpowered && slices.ContainsFunc(m.metal.edge, func(e int) bool { return m.metal.tells[e] == i }) {
		return ""
	}
	return v.Text
}

// startMetal has the metal start as tx is: at the rest that it comes to with that, but for each temperature that a signal starts
// with a text of. Such signals, and the others told that have a text, read what they show until something that the metal goes by
// changes. What no text is of reads what the metal comes to.
func (m *Core) startMetal(tx *txn) error {
	c := m.metal
	drawn := map[int]int{} // by a signal, one that shows it but for a draw
	for i := range m.sig.order {
		if of, ok := m.sig.graph.Drawn(i); ok && m.startsWith(i) != "" {
			drawn[of] = i
		}
	}
	m.unread(tx)
	c.last = m.known(tx)
	for range mostStarts {
		meant, err := m.rest(drawn)
		if err != nil {
			return err
		}
		found := m.found(tx)
		if !c.changed(found) {
			c.stands = meant
			break
		}
		c.last = found
	}
	return nil
}

// mostStarts bounds how often the metal comes to a rest anew because fans go by a temperature that it came to. One that has none
// after that starts from the last, and does not stand.
const mostStarts = 16

// rest has the metal at the rest that c.last comes to, but for what a text is shown of, as startMetal says, and says whether the
// equations are meant for that.
func (m *Core) rest(drawn map[int]int) (meant bool, err error) {
	c := m.metal
	in := c.input(c.last)
	bodies, out, err := c.dev.Rest(in)
	if err != nil { // nothing takes the heat of a part, as with every fan off: then it starts as warm as the air
		if bodies, out, err = c.dev.Step(c.dev.Start(in.Edge.Air.Temperature), in, step.Seconds()); err != nil {
			return false, err
		}
	}
	c.bodies, c.stands, c.still = bodies, false, false
	m.tellSignals(&in, &out)
	for i, at := range c.tells {
		text := m.startsWith(at)
		if by, ok := drawn[at]; ok && text == "" {
			text = m.startsWith(by)
		}
		n, scale, ok := grammar.Number(text)
		if !ok {
			continue
		}
		c.told[i] = signal.Told{Value: n, Scale: scale}
		if body := slices.Index(c.sensors, i); body >= 0 {
			c.dev.Seen(body, float64(n)/grammar.Unit, &in, &c.bodies, &out)
		}
	}
	return !out.OutOfRange, nil
}

// step is how far the metal goes on at a tick.
const step = time.Second

// unread gives each signal that the metal goes by, but for the inputs, what it would read if it could be sampled.
func (m *Core) unread(tx *txn) {
	m.takeStock(tx)
	of := m.samples.of
	of.Live = slices.Repeat([]bool{true}, len(of.Live))
	texts := m.sampleAs(tx, of)
	for i := range m.metal.reads {
		if r := &m.metal.reads[i]; r.input == "" {
			n, _, _ := grammar.Number(texts[r.signal])
			r.unread = float64(n) / grammar.Unit
		}
	}
}

// found is the last that the metal went by, with the readings that a tick would sample now that its signals are told. What tx has
// of a signal that no text was shown of came of the definitions, so that only what the machine had before it counts as read.
func (m *Core) found(tx *txn) known {
	m.takeStock(tx)
	m.takeLast(&txn{base: m.head, alarms: m.head.alarms}, m.sig.every)
	texts := m.sampleAs(tx, m.samples.of)
	k := m.metal.last
	k.readings = slices.Clone(k.readings)
	for i, r := range m.metal.reads {
		if n, _, ok := grammar.Number(texts[r.signal]); ok {
			k.readings[i] = float64(n) / grammar.Unit
		}
	}
	return k
}

// sampleAs samples of with the regions as tx has them.
func (m *Core) sampleAs(tx *txn, of signal.Sampling) []string {
	of.On = func(region string) bool { return lit(tx.text(statekey.Key(region))) }
	of.Again = false
	return m.samples.by.Sample(of)
}

// body is the temperature of a part, or after them all of a supply.
func (c *metal) body(i int) *float64 {
	if n := len(c.bodies.Parts); i >= n {
		return &c.bodies.Supplies[i-n]
	}
	return &c.bodies.Parts[i]
}

// tellSignals has the signals read what a step came to.
func (m *Core) tellSignals(in *inside.Input, out *inside.Output) {
	c := m.metal
	c.dev.Told(in, out, func(i int, is float64) { m.toldAt(i, m.sig.graph.Tell(c.tells[i], is)) })
}

func (m *Core) toldAt(i int, is signal.Told) {
	m.metal.told[i] = is
	m.samples.of.Told[m.metal.tells[i]] = &m.metal.told[i]
}

// tellEdge has tx set the signals that tell what crosses the edge of the machine also where they have no power, and hold what
// they would read by told.
func (m *Core) tellEdge(tx *txn, told []signal.Told) {
	tx.crosses = m.crossing(tx.slot, told)
	for _, i := range m.metal.edge {
		at := m.metal.tells[i]
		if v, _ := tx.slot(at); v.Validity == Unpowered {
			tx.setSlot(at, cell{v: v})
		}
	}
}

// crossing is what the signals of the edge that have no power, in the state of which slot is, would read by told.
func (m *Core) crossing(slot func(int) (Value, bool), told []signal.Told) map[statekey.Key]string {
	var out map[statekey.Key]string
	for _, i := range m.metal.edge {
		at := m.metal.tells[i]
		if v, _ := slot(at); v.Validity == Unpowered {
			if out == nil {
				out = map[statekey.Key]string{}
			}
			out[m.sig.lay.keys[at]] = told[i].String()
		}
	}
	return out
}

// tellAgain has tx tell the signals what the metal comes to with the power that tx has, for those that are back with it: what
// they were told last is of before.
func (m *Core) tellAgain(tx *txn) {
	c := m.metal
	tx.told = nil
	k := m.known(tx)
	if c.goesOn(k) {
		return
	}
	in := c.input(k)
	if _, out, err := c.dev.Step(c.bodies, in, step.Seconds()); err == nil {
		tx.told = make([]signal.Told, len(c.tells))
		c.dev.Told(&in, &out, func(i int, is float64) { tx.told[i] = m.sig.graph.Tell(c.tells[i], is) })
	}
}

// toldIn is what the signals are told in tx, by their places in tells.
func (m *Core) toldIn(tx *txn) []signal.Told {
	if tx.told != nil {
		return tx.told
	}
	return m.metal.told
}

// retold has the signals read what told has, which a transaction that is done told them. That is of no step, so the next tick
// takes one, also where the power is by then as it was before.
func (m *Core) retold(told []signal.Told) {
	for i, is := range told {
		m.toldAt(i, is)
	}
	m.metal.stands, m.metal.still = false, false
}

// goesOn says whether a step by k would leave all as it is, so that none is taken.
func (c *metal) goesOn(k known) bool { return c.stands && !c.changed(k) || c.still && k.same(c.last) }

// changed says whether k is other than what the machine started with. What a signal's own draws can make of it is no change.
func (c *metal) changed(k known) bool {
	for i, r := range c.reads {
		if math.Abs(k.readings[i]-c.last.readings[i]) > 2*r.swing || k.given[i] != c.last.given[i] {
			return true
		}
	}
	return !k.powered(c.last)
}

// goOn takes the metal through the second that ends with the tick of tx, before that samples. It goes by what the machine was as
// the second ended.
func (m *Core) goOn(tx *txn) {
	c := m.metal
	k := m.known(tx)
	if c.goesOn(k) {
		return
	}
	c.stands = false
	in := c.input(k)
	bodies, out, err := c.dev.Step(c.bodies, in, step.Seconds())
	c.last = k
	if err != nil { // no reading makes one, as each is held to what a step takes
		c.beyond++
		return
	}
	was := c.bodies
	c.bodies = bodies
	c.still = slices.Equal(bodies.Parts, was.Parts) && slices.Equal(bodies.Supplies, was.Supplies) &&
		slices.Equal(bodies.Dies, was.Dies) && slices.Equal(bodies.Speeds, was.Speeds)
	if out.OutOfRange {
		c.beyond++
		c.still = false // each such second counts
	}
	m.tellSignals(&in, &out)
}

// renewMetal has parts that came from outside of the machine, new or not, be as warm as the air at the inlet, also where that was
// told a moment ago. What a part that is out would be is of nobody's interest: the model has its body go on in the stream, where
// it soon is as warm as what passes and takes no more heat.
func (m *Core) renewMetal(parts []string) {
	c := m.metal
	now, tx := c.last, &txn{base: m.head, alarms: m.head.alarms}
	now.readings = slices.Clone(now.readings)
	for i := range c.reads {
		if n, told := m.outside(tx, &c.reads[i]); told {
			now.readings[i] = n
		}
	}
	for i, t := range slices.Concat(c.parts, c.sources) {
		if slices.Contains(parts, t.name) {
			air := c.input(now).Edge.Air.Temperature
			*c.body(i) = air
			if i < len(c.bodies.Dies) {
				c.bodies.Dies[i] = air
			}
			c.stands, c.still = false, false
		}
	}
}

// OutOfRange counts the seconds that ended with air, coolant or a part so warm or so cold that the equations are not meant for
// it. A machine without physics has none.
func (m *Core) OutOfRange() uint64 { return m.pub.beyond.Load() }

// snapMetal is the metal in a snapshot. A number is written so that the same one is read back.
type snapMetal struct {
	Parts      map[string]float64 `json:"parts"`
	Supplies   map[string]float64 `json:"supplies"`
	Dies       map[string]float64 `json:"dies,omitempty"`   // of each part, where any has a die
	Speeds     map[string]float64 `json:"speeds,omitempty"` // of each mover that a curve drives
	Told       map[string]string  `json:"told"`
	Stands     bool               `json:"stands"`
	OutOfRange uint64             `json:"outOfRange"`
}

// snapMetal is the metal between two steps.
func (m *Core) snapMetal() *snapMetal {
	c := m.metal
	if c == nil {
		return nil
	}
	s := &snapMetal{Parts: map[string]float64{}, Supplies: map[string]float64{}, Dies: map[string]float64{},
		Speeds: map[string]float64{}, Told: map[string]string{}, OutOfRange: c.beyond}
	s.Stands = c.stands && !c.changed(m.known(&txn{base: m.head, alarms: m.head.alarms, lostFeeds: m.lostFeeds}))
	for i, p := range c.parts {
		s.Parts[p.name] = c.bodies.Parts[i]
		if c.bodies.Dies != nil {
			s.Dies[p.name] = c.bodies.Dies[i]
		}
	}
	for i, at := range c.curved {
		s.Speeds[c.movers[at].name] = c.bodies.Speeds[i]
	}
	for i, p := range c.sources {
		s.Supplies[p.name] = c.bodies.Supplies[i]
	}
	for i, at := range c.tells {
		s.Told[m.sig.order[at]] = c.told[i].String()
	}
	return s
}

// hottestBody is the most degrees that a snapshot has of a part.
const hottestBody = 1e12

// warmthOf is what s, a snapshot's, says of the metal, or false where it is of other parts or signals.
func (m *Core) warmthOf(s *snapMetal) (*warmth, bool) {
	c := m.metal
	if c == nil {
		return nil, false
	}
	w := &warmth{bodies: c.dev.Start(0), stands: s.Stands, beyond: s.OutOfRange}
	bad := false
	// take reads into to the number that from has of name.
	take := func(to *float64, from map[string]float64, name string, least, most float64) {
		at, ok := from[name]
		*to, bad = at, bad || !ok || !(at >= least && at <= most)
	}
	for i, p := range c.parts {
		take(&w.bodies.Parts[i], s.Parts, p.name, -hottestBody, hottestBody)
		if w.bodies.Dies != nil {
			take(&w.bodies.Dies[i], s.Dies, p.name, -hottestBody, hottestBody)
		}
	}
	for i, p := range c.sources {
		take(&w.bodies.Supplies[i], s.Supplies, p.name, -hottestBody, hottestBody)
	}
	for i, at := range c.curved {
		take(&w.bodies.Speeds[i], s.Speeds, c.movers[at].name, 0, 1)
	}
	for _, at := range c.tells {
		n, scale, ok := grammar.Number(s.Told[m.sig.order[at]])
		w.told, bad = append(w.told, signal.Told{Value: n, Scale: scale}), bad || !ok
	}
	return w, !bad && len(s.Parts) == len(c.parts) && len(s.Supplies) == len(c.sources) && len(s.Told) == len(c.tells) &&
		len(s.Dies) == len(w.bodies.Dies) && len(s.Speeds) == len(c.curved)
}

// restoreMetal has the metal be as w was, once the machine is as the snapshot of w, or where that had none start as the machine
// now is.
func (m *Core) restoreMetal(w *warmth) {
	c := m.metal
	if c == nil {
		return
	}
	tx := &txn{base: m.head, alarms: m.head.alarms, lostFeeds: m.lostFeeds}
	if w == nil {
		c.beyond = 0
		// Its numbers made a device as the machine was built, and no reading is one that a step refuses.
		_ = m.startMetal(tx)
		return
	}
	told := c.told
	bodies := inside.State{Parts: slices.Clone(w.bodies.Parts), Supplies: slices.Clone(w.bodies.Supplies),
		Dies: slices.Clone(w.bodies.Dies), Speeds: slices.Clone(w.bodies.Speeds)}
	c.warmth = warmth{bodies: bodies, told: told, stands: w.stands, beyond: w.beyond}
	for i, is := range w.told {
		m.toldAt(i, is)
	}
	m.unread(tx)
	c.last, c.still = m.known(tx), false
}

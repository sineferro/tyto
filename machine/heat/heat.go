// SPDX-License-Identifier: BSD-3-Clause

// Package heat puts the physics of a hardware file before updraft, which works out what a device draws and how warm it gets. It
// changes names, units and places, and has no equation and no number of its own but those of the units.
package heat

import (
	"math"
	"slices"

	"github.com/sineferro/roost/platform/physics"
	"github.com/sineferro/updraft/edge"
	"github.com/sineferro/updraft/inside"
	"github.com/sineferro/updraft/loss"
)

// What a unit of the signals comes to in SI.
const (
	cubicMetresAMinute = 60     // in a m3/s
	litresAMinute      = 60_000 // in a m3/s
)

// What updraft takes, beyond which a reading is held.
const (
	coldest, hottest = -273.15, 1000 // C
	mostWatts        = 1e9
	mostFlow         = 1e6 // m3/s
	clean, foulest   = 1, 1e6
	instant          = 1e-9 // s, the shortest step, in which nothing warms
)

// Device is a device as updraft knows it, beside the signals that go in and come out. Nothing changes it.
type Device struct {
	*inside.Model
	from  *physics.Device
	moved []bool // of each coolant, whether a mover of the device moves it
	fouls bool   // whether a signal says of any part how dirty it is
	tells []tell
}

// New is the device of d, or an error where its numbers make none.
func New(d *physics.Device) (*Device, error) {
	spec, err := specOf(d)
	if err != nil {
		return nil, err
	}
	model, err := inside.New(spec)
	if err != nil {
		return nil, err
	}
	out := &Device{Model: model, from: d, tells: tellsOf(d)}
	out.fouls = slices.ContainsFunc(d.Parts, func(p physics.Part) bool { return p.Foul != "" })
	for _, c := range spec.Coolant {
		moved := false
		for _, s := range c.Stages {
			moved = moved || len(s.Movers) > 0
		}
		out.moved = append(out.moved, moved)
	}
	return out, nil
}

func specOf(d *physics.Device) (inside.Spec, error) {
	s := inside.Spec{Feeds: len(d.Feeds), Line: d.Air.Line}
	for _, p := range d.Parts {
		s.Parts = append(s.Parts, inside.Part{Idle: p.Idle, Busy: p.Busy, Ready: p.Ready, ClockExponent: p.ClockExponent,
			Leaks: p.Leaks, LeaksFrom: p.LeaksFrom, Lowest: p.Lowest, Body: inside.Body(p.Body)})
	}
	for _, m := range d.Movers {
		s.Movers = append(s.Movers, inside.Mover{Still: m.Still, Turning: m.Turning})
	}
	for _, p := range d.Supplies {
		curve := loss.Curve{Fixed: p.Loss[0], Linear: p.Loss[1], Square: p.Loss[2]}
		if p.Efficiency != nil {
			points := make([]loss.Point, len(p.Efficiency))
			for i, at := range p.Efficiency {
				points[i] = loss.Point(at)
			}
			var err error
			if curve, err = loss.Fit(points); err != nil {
				return s, err
			}
		}
		s.Supplies = append(s.Supplies, inside.Supply{Feed: p.Feed, Rated: p.Rated, Loss: curve, Body: inside.Body(p.Body)})
	}
	if len(d.Supplies) > 0 {
		for _, f := range d.Feeds {
			s.Shares = append(s.Shares, f.Share)
		}
	}
	for _, a := range d.Air.Streams {
		s.Air = append(s.Air, streamOf(a))
	}
	for _, c := range d.Coolant {
		one := streamOf(c.Stream)
		one.Passes = c.Passes
		s.Coolant = append(s.Coolant, one)
	}
	return s, nil
}

func streamOf(from physics.Stream) inside.Stream {
	s := inside.Stream{Full: from.Full, Capacity: from.Capacity, Exponent: from.Exponent, Walls: from.Walls,
		Chassis: from.Chassis, Hole: from.Hole}
	for _, t := range from.Stages {
		s.Stages = append(s.Stages, inside.Stage{Movers: t.Movers, Parts: placesOf(t.Parts), Supplies: placesOf(t.Supplies),
			Mixes: t.Mixes})
	}
	return s
}

func placesOf(from []physics.Place) (out []inside.Place) {
	for _, p := range from {
		out = append(out, inside.Place(p))
	}
	return out
}

// Reads are the signals that Input reads, each once.
func (d *Device) Reads() (all []string) {
	seen := map[string]bool{"": true}
	add := func(ids ...string) {
		for _, id := range ids {
			if !seen[id] {
				seen[id], all = true, append(all, id)
			}
		}
	}
	add(d.from.Air.Inlet, d.from.Air.Flow)
	for _, c := range d.from.Coolant {
		add(c.Inlet, c.Flow, c.Open)
	}
	for _, p := range d.from.Parts {
		add(p.Load, p.Cap, p.Job, p.Foul)
	}
	for _, m := range d.from.Movers {
		add(m.Speed)
	}
	return all
}

// On says of each part, mover and supply whether it is in, whole and has power.
type On struct{ Parts, Movers, Supplies []bool }

// Input is what the device is told for a step. Read is the reading of a signal, and given says whether a value for it came from
// outside: until one did, the fans and pumps of the device say what flows. A coolant that no mover of the device moves has the
// flow that its signal starts at. A reading that is no such number as the device can be told is held to the nearest. A device
// with supplies of which none works is dark, whatever on says of the rest.
func (d *Device) Input(on On, read func(signal string) float64, given func(signal string) bool) inside.Input {
	or := func(signal string, otherwise, least, most float64) float64 {
		if signal == "" {
			return otherwise
		}
		return min(max(read(signal), least), most)
	}
	parts, movers := len(d.from.Parts), len(d.from.Movers)
	numbers := make([]float64, 2*parts+movers)
	if len(on.Supplies) > 0 && !slices.Contains(on.Supplies, true) {
		on.Parts, on.Movers = make([]bool, parts), make([]bool, movers)
	}
	in := inside.Input{PartOn: on.Parts, MoverOn: on.Movers, SupplyOn: on.Supplies, Ready: make([]bool, parts),
		Load: numbers[:parts:parts], Cap: numbers[parts : 2*parts : 2*parts], Speed: numbers[2*parts:]}
	if d.fouls {
		in.Foul = make([]float64, parts)
	}
	for i := range d.from.Parts {
		p := &d.from.Parts[i]
		if d.fouls {
			in.Foul[i] = or(p.Foul, clean, clean, foulest)
		}
		most := 1.0
		if p.Idle == 0 && p.Busy == 1 { // its load is its draw in watts
			most = mostWatts
		}
		in.Load[i] = or(p.Load, 0, 0, most)
		in.Cap[i] = or(p.Cap, math.Inf(1), 0, mostWatts)
		in.Ready[i] = p.Job != "" && read(p.Job) != 0
	}
	for i := range d.from.Movers {
		in.Speed[i] = or(d.from.Movers[i].Speed, 1, 0, 1)
	}
	flow := func(signal string, unit float64) edge.Stream {
		return edge.Stream{Told: true, Flow: min(max(read(signal)/unit, -mostFlow), mostFlow)}
	}
	air := &d.from.Air
	in.Edge.Air.Temperature = or(air.Inlet, 0, coldest, hottest)
	if air.Flow != "" && given(air.Flow) {
		in.Edge.Air.Stream = flow(air.Flow, cubicMetresAMinute)
	}
	for i := range d.from.Coolant {
		c := &d.from.Coolant[i]
		one := edge.Coolant{Temperature: or(c.Inlet, 0, coldest, hottest)}
		if c.Flow != "" && (!d.moved[i] || given(c.Flow)) {
			one.Stream = flow(c.Flow, litresAMinute)
		}
		in.Edge.Coolant = append(in.Edge.Coolant, one)
		in.Open = append(in.Open, or(c.Open, 1, 0, 1))
	}
	return in
}

// Tells are the signals that Told has a value for, in its order.
func (d *Device) Tells() []string {
	out := make([]string, len(d.tells))
	for i, t := range d.tells {
		out[i] = t.signal
	}
	return out
}

// Edge says of each of Tells whether what it is told crosses the edge of the device: power, the heat and the flow of its coolant,
// and what the air around it takes.
func (d *Device) Edge() []bool {
	out := make([]bool, len(d.tells))
	for i, t := range d.tells {
		out[i] = t.edge
	}
	return out
}

// Told has each is take the value of one of Tells, by its place, in the unit of the signal, after a step of in that came to out.
func (d *Device) Told(in *inside.Input, out *inside.Output, each func(i int, is float64)) {
	speed := make([]float64, len(in.Speed))
	for i, on := range in.MoverOn {
		if on {
			speed[i] = in.Speed[i]
		}
	}
	for i := range d.tells {
		each(i, d.tells[i].of(output{out, speed}))
	}
}

// Parts, Movers and Supplies are what the lists of On are of, by place: the part of the machine that each is, and the region that
// has to be on for it to have power, "" where that is the part's own.
func (d *Device) Parts() (names, while []string) {
	for _, p := range d.from.Parts {
		names, while = append(names, p.Name), append(while, p.While)
	}
	return names, while
}

// Fouls are the signals that say how dirty a part is, by part.
func (d *Device) Fouls() map[string]string {
	out := map[string]string{}
	for _, p := range d.from.Parts {
		if p.Foul != "" {
			out[p.Name] = p.Foul
		}
	}
	return out
}

// Movers is as Parts.
func (d *Device) Movers() (names, while []string) {
	for _, m := range d.from.Movers {
		names, while = append(names, m.Name), append(while, m.While)
	}
	return names, while
}

// Supplies is as Parts, with the feed that each hangs on.
func (d *Device) Supplies() (names, feeds []string) {
	for _, s := range d.from.Supplies {
		names, feeds = append(names, s.Name), append(feeds, d.from.Feeds[s.Feed].Name)
	}
	return names, feeds
}

// Watts are what part i alone draws while its sensor is at a temperature, with the readings of read, as updraft has it.
func (d *Device) Watts(i int, sensor float64, read func(signal string) float64) (float64, error) {
	on := On{Parts: make([]bool, len(d.from.Parts)), Movers: make([]bool, len(d.from.Movers)),
		Supplies: slices.Repeat([]bool{true}, len(d.from.Supplies))}
	on.Parts[i] = true
	in := d.Input(on, read, func(string) bool { return false })
	// The sensor is warmer than the body by the watts, and what leaks goes by the sensor: each round comes nearer to both.
	watts, body := math.Inf(1), sensor
	for range 100 {
		state := d.Start(body)
		_, out, err := d.Step(state, in, instant)
		if err != nil {
			return 0, err
		}
		before := watts
		watts, body = out.Power.Parts[i].Watts, d.Seen(i, sensor, &state, &out)
		if math.Abs(watts-before) <= 1e-6 {
			break
		}
	}
	return watts, nil
}

// Seen is the temperature of the body of a part, or after all of these of a supply, whose sensor reads sensor where a step that
// left the bodies at state came to out.
func (d *Device) Seen(body int, sensor float64, state *inside.State, out *inside.Output) float64 {
	bodies, warm := state.Parts, out.Parts
	if n := len(bodies); body >= n {
		body, bodies, warm = body-n, state.Supplies, out.Supplies
	}
	return sensor - (warm[body].Temperature - bodies[body])
}

// Sensors are the signals that are told the temperature of each part, and then of each supply, "" for one that has none.
func (d *Device) Sensors() []string {
	var out []string
	for _, p := range d.from.Parts {
		out = append(out, p.Tells[physics.Temperature])
	}
	for _, s := range d.from.Supplies {
		out = append(out, s.Tells[physics.Temperature])
	}
	return out
}

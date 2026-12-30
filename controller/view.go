// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/tyto/machine"
)

// View is what a read is answered from: the machine at one instant, and what a stale surface copied beside it. What needs the
// machine alone takes Machine; a write does, since it is judged on the machine as it stands.
type View struct {
	Machine machine.Instant // as the controller has it, its beliefs over the truth
	Copy    *Copy           // what a stale surface holds in place of what has gone on since; nil for a view of what is
	told    *telling        // nil until an answer is made on the view
}

// Live is the view of what the controller holds now, over snap.
func Live(snap machine.Instant) View { return View{Machine: snap} }

// With is what another controller answers from where view is the one before it: snap for the machine, and the same copy.
func (view View) With(snap machine.Instant) View { return View{Machine: snap, Copy: view.Copy} }

// Copy is what a surface copied beside the machine as it went stale.
type Copy struct {
	// Memories are what each controller held of its own, by its id. A read shows what one of no memory here holds now.
	Memories map[string]*Memory
	// Samples are the metric report entries as they stood, by their ids. One of no sample shows its quantity as the view has it.
	Samples map[string]Sample
}

// Sample is a metric report entry: its value, and when its refresh was on the controller's clock.
type Sample struct {
	Value machine.Value
	At    time.Time
}

// telling is the clock of one controller as an answer of its was begun, so that the answer tells one time however long it takes.
type telling struct {
	of *Sim
	reading
}

// Frozen is the views a surface froze as it went stale, at At: the exposing controller's own, and that of each relayed
// controller that keeps a view of its own, by id. A relayed controller that keeps none answers on the truth beneath
// the exposing controller's.
type Frozen struct {
	At      time.Time
	Own     View
	Relayed map[string]View
}

// Ongoing is snap with the time of clk, which goes on: an answer made on a copy is dated as it is given.
func Ongoing(snap machine.Instant, clk clock.Clock) machine.Instant { return ongoing{snap, clk} }

type ongoing struct {
	machine.Instant
	clk clock.Clock
}

func (o ongoing) Now() time.Time { return o.clk.Now() }

// Frozen is what r answers on in place of the machine, as Stale gave it when r last took its view; nil for none.
func (r *Request) Frozen() *Frozen { return r.frozen }

// view is what a read of r is answered from.
func (s *Sim) view(r *Request) View {
	r.frozen = nil
	if r.Stale != nil {
		r.frozen = r.Stale()
	}
	if r.frozen != nil {
		return r.frozen.Own
	}
	return Live(s.m.View())
}

// remembered is the controller's memory that a read of view shows, nil where it shows what the controller holds now.
func (s *Sim) remembered(view View) *Memory {
	if view.Copy == nil {
		return nil
	}
	return view.Copy.Memories[s.id]
}

// timing is view as an answer of this controller's is made on it.
func (s *Sim) timing(view View) View {
	view.told = &telling{s, s.clock.on(view)}
	return view
}

// readingAt is the clock as it is set for an answer that is made on view.
func (s *Sim) readingAt(view View) reading {
	if view.told != nil && view.told.of == s {
		return view.told.reading
	}
	return s.clock.on(view)
}

// setAsOf is the clock as it was set as of view, which the dates that view holds are told by.
func (s *Sim) setAsOf(view View) reading {
	if m := s.remembered(view); m != nil {
		return m.clock
	}
	return s.readingAt(view)
}

// Time is the time on the controller's clock as of view, the reference's for no controller.
func (s *Sim) Time(view View) time.Time {
	now := view.Machine.Now()
	if s == nil {
		return now
	}
	return s.readingAt(view).tell(now)
}

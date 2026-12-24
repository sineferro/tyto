// SPDX-License-Identifier: BSD-3-Clause

package probe

import (
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/emulated"
)

const pinsEvery = 100 * time.Millisecond

// Pin is a pin the firmware drove: its level as first read, before the firmware had time to drive it, and as last read, and
// how often it was read changed from one whole sweep to the next, which a pin that toggles faster than the sweeps understates.
// The first whole sweep after a restart is no change: a restart adds one only where the firmware drives the pin again from
// the level that sweep read.
type Pin struct {
	Name       string
	Rest, Last bool
	Changes    int
}

// outputs are the line keys the firmware drives; every other line of a file is one tyto sets.
var outputs = []string{"power-out", "reset-out", "nmi-out"}

type pin struct {
	Pin
	gone, read, changed bool
}

// pins follows the levels of every pin the machine may have. The monitor's own list of them is longer than an answer
// may be, so each name is asked and a refused one is dropped.
type pins struct {
	all    []pin
	resets uint64
	swept  bool // a sweep was whole
	rebase bool // a reset came since the last whole sweep, whose levels are then the firmware's start, not its changes
	broken bool // a sweep met an error of the monitor, after which none is made
}

func newPins(rec *platform.Recipe) *pins {
	driven := map[string]bool{}
	for key, l := range rec.Lines {
		if !slices.Contains(outputs, key) {
			driven[l.Pin] = true
		}
	}
	p := &pins{}
	groups := []string{}
	for c := 'A'; c <= 'Z'; c++ {
		groups = append(groups, string(c))
	}
	for _, g := range append(groups, "AA", "AB", "AC") {
		for n := range 8 {
			if name := "gpio" + g + strconv.Itoa(n); !driven[name] {
				p.all = append(p.all, pin{Pin: Pin{Name: name}})
			}
		}
	}
	return p
}

// sweep reads every pin once. A sweep that a reset came before or during is thrown away: the pins it read may not yet be
// at rest again.
func (p *pins) sweep(c *emulated.Controller) {
	if p.broken {
		return
	}
	level := make([]bool, len(p.all))
	stale := false
	for i := range p.all {
		if p.all[i].gone {
			continue
		}
		v, resets, err := c.Pin(p.all[i].Name)
		if resets > p.resets {
			p.resets, stale = resets, true
		}
		switch {
		case errors.Is(err, emulated.ErrNoPin):
			p.all[i].gone = true
		case errors.Is(err, emulated.ErrIdle):
			return // the emulator ended, which its word says
		case err != nil:
			p.broken = true
			return
		}
		level[i] = v
	}
	if stale {
		p.rebase = true
		return
	}
	p.swept = true
	rebase := p.rebase
	p.rebase = false
	for i := range p.all {
		x := &p.all[i]
		if x.gone {
			continue
		}
		switch {
		case !x.read:
			x.read, x.Rest = true, level[i]
		case !rebase && x.Last != level[i]:
			x.Changes++
		}
		x.Last = level[i]
		x.changed = x.changed || x.Last != x.Rest
	}
}

// driven is the pins that were ever read other than at rest, at most maxItems of them, or why they are not known.
func (p *pins) driven() (out []Pin, more bool, unknown string) {
	switch {
	case p.broken:
		return nil, false, "the monitor stopped answering"
	case !p.swept:
		return nil, false, "no sweep completed"
	}
	for _, x := range p.all {
		switch {
		case !x.changed:
		case len(out) == maxItems:
			return out, true, ""
		default:
			out = append(out, x.Pin)
		}
	}
	return out, false, ""
}

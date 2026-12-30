// SPDX-License-Identifier: BSD-3-Clause

package board

import (
	"context"
	"math"
	"strconv"
	"sync"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/qemu/devices/espi"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/emulated"
	"github.com/sineferro/tyto/machine"
)

// bootWait bounds how long a request of the host's is held until the wires of the eSPI bus show the computer as the machine
// had it when the request came.
const bootWait = 3 * time.Second

// codeWait bounds how long a POST code is held until the wires were set to the machine that gave it. What the emulator then takes
// to meet them has a bound of its own.
const codeWait = time.Second

// wires is how far the eSPI bus's wires were set to the machine: the seq of the last batch they were set to, and a channel
// closed at the next.
type wires struct {
	mu   sync.Mutex
	core *machine.Core
	seq  uint64
	next chan struct{}
}

func newWires() *wires { return &wires{next: make(chan struct{})} }

func (w *wires) set(mo Machine, seq uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.core, w.seq = mo.Core, seq
	close(w.next)
	w.next = make(chan struct{})
}

func (w *wires) at() (*machine.Core, uint64, <-chan struct{}) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.core, w.seq, w.next
}

// followComputer keeps the wires of the eSPI bus at the computer the BMC powers, until ctx ends. The machine counts its resets
// and how often its power went, so that a reset or a power cycle that is over by the time this looks is still seen. It waits for
// no lock of the node's, as a request of the host's waits for it. Each state goes to set.
func (e *Controller) followComputer(ctx context.Context, set func(espi.Computer)) {
	mo := e.node.Machine()
	view := mo.View()
	now, seq := follows{resets: resetsIn(mo, view), cuts: machine.PowerCuts(view, mo.Computer)}.at(mo, view), view.Seq()
	for {
		set(now.Computer)
		e.wires.set(mo, seq)
		batches, more, whole := mo.Events(seq)
		for len(batches) == 0 && whole && more != nil {
			select {
			case <-ctx.Done():
				return
			case <-more:
			}
			batches, more, whole = mo.Events(seq)
		}
		if len(batches) == 0 && whole {
			// The machine has stopped: the node runs another where it moved, whose computer ran on, and none once it ends.
			cur := e.node.Machine()
			if cur.Core == mo.Core {
				<-ctx.Done()
				return
			}
			mo = cur
			now.cuts = machine.PowerCuts(mo.View(), mo.Computer) // each machine counts from its own beginning
		}
		view := mo.View()
		now, seq = now.at(mo, view), view.Seq()
	}
}

// follows is the computer as the wires are to show it, and the machine's own counts then of its resets and of how often its power
// went.
type follows struct {
	espi.Computer
	resets string
	cuts   uint64
}

// at is the computer that was now as view has it, by whatever it came to that: any number of resets shows as one, as of cycles.
func (now follows) at(mo Machine, view machine.Instant) follows {
	if resets := resetsIn(mo, view); resets != now.resets {
		now.Resets, now.resets = now.Resets+1, resets
	}
	if cuts := machine.PowerCuts(view, mo.Computer); cuts != now.cuts {
		now.Cycles, now.cuts = now.Cycles+1, cuts
	}
	now.Power = powerOnBus(mo, view)
	return now
}

func resetsIn(mo Machine, view machine.Instant) string {
	v, _ := view.Value(statekey.Region(mo.Computer, statekey.Resets))
	return v.Text
}

// powerOnBus is the power of the computer as its chipset shows it. One whose OS is stopping is on until it is off.
func powerOnBus(mo Machine, view machine.Instant) espi.Power {
	switch v, _ := view.Value(statekey.Region(mo.Computer, statekey.PowerRegion)); v.Text {
	case statekey.PowerOn, statekey.PoweringOff:
		return espi.On
	case statekey.PoweringOn:
		return espi.Starting
	}
	return espi.Off
}

// reached returns once the wires were set to the machine core as it was at seq, or later, or to another that the node runs in its
// place, or ctx ends.
func (w *wires) reached(ctx context.Context, core *machine.Core, seq uint64) {
	for {
		on, at, next := w.at()
		if on == core && at >= seq || on != core && stopped(core) {
			return
		}
		select {
		case <-next:
		case <-ctx.Done():
			return
		}
	}
}

// stopped says whether core is a machine that has stopped, as one does before the node runs another.
func stopped(core *machine.Core) bool {
	_, more, _ := core.Events(core.View().Seq())
	return more == nil
}

// inBoot holds a request of the host's until the eSPI bus shows the computer as the machine has it now: a chipset lets the
// host out of its reset before the host can ask anything.
func (e *Controller) inBoot(ctx context.Context) {
	if !e.c.OnESPI() {
		return
	}
	mo := e.node.Machine()
	ctx, cancel := clock.WithTimeout(ctx, e.clk, bootWait)
	defer cancel()
	e.wires.reached(ctx, mo.Core, mo.View().Seq())
	e.c.SettleComputer(ctx)
}

// post gives the firmware what the host's POST did, once the wires were set to the computer as it was then: a chipset lets the
// host out of its reset before the host can write a code.
func (e *Controller) post(ctx context.Context, mo Machine, seq uint64, p emulated.Posted) {
	if len(p.Codes) > 0 && e.c.OnESPI() {
		e.holdCode(ctx, mo, seq)
	}
	e.c.Post(p)
}

func (e *Controller) holdCode(ctx context.Context, mo Machine, seq uint64) {
	ctx, cancel := clock.WithTimeout(ctx, e.clk, codeWait)
	defer cancel()
	e.wires.reached(ctx, mo.Core, seq)
}

// chipset is what the host's chipset answers the firmware: the signal that the recipe names, and the computer's clock.
func (e *Controller) chipset() emulated.Chipset {
	return emulated.Chipset{
		Temperature: func() (int, bool) {
			v, ok := e.node.Machine().View().Value(statekey.Quantity(e.recipe.ESPI.Temperature))
			c, err := strconv.ParseFloat(v.Text, 64)
			if !ok || v.Validity != machine.Valid || err != nil || math.IsNaN(c) {
				return 0, false
			}
			return int(math.Round(min(max(c, -1000), 1000))), true
		},
		Now: func() time.Time {
			mo := e.node.Machine()
			return e.node.Clock.Now().Add(machine.ClockOffsetOf(mo.View(), mo.Computer))
		},
	}
}

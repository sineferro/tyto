// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform/statekey"
)

// ErrSettle is a machine that does not settle within the steps Settle takes, or whose act is refused.
var ErrSettle = errors.New("machine: the machine does not settle")

// ErrMidBoot is a start state that holds a region at a value its machine does not settle at.
var ErrMidBoot = errors.New("machine: a start state that holds a region at a value the machine does not settle at")

// maxSettleSteps bounds the instants Settle steps through.
var maxSettleSteps = 1 << 12

// Settle runs cfg's machine from every region at its chart's start and AC lost, through acts, in virtual time it advances
// itself to each transition due until none is left. It returns the regions' values it settled at and the regions no
// event changed. cfg's clock is not used, and its state is read only for what is not a region.
func Settle(cfg Config, acts []Command) (map[statekey.Key]Value, []statekey.Key, error) {
	clk := &settleClock{now: time.Unix(0, 0).UTC()}
	cfg.Clock, cfg.History = clk, 1<<16
	cfg.Physics = nil // no time goes by in which anything could warm
	given := cfg.State
	cfg.State = make(map[statekey.Key]Value, len(given)+1)
	for k, v := range given {
		if k.Class() != statekey.RegionKey {
			cfg.State[k] = v
		}
	}
	cfg.State[statekey.UnitPower] = Value{Text: statekey.ACOff, Validity: Valid}
	m, err := newCore(cfg)
	if err != nil {
		return nil, nil, err
	}
	for _, c := range acts {
		m.tick(clk.now, clk.now) // no time goes by between the acts, and a guard may read a signal of what the last one powered
		if r := m.apply(owned(c)); r.Outcome != Applied {
			return nil, nil, ErrSettle
		}
	}
	for steps := 0; !m.idle(); steps++ {
		if steps == maxSettleSteps {
			return nil, nil, ErrSettle
		}
		clk.now = m.sched.due[slices.IndexFunc(m.sched.due, pending.moves)].Due
		m.drain(clk.now)
	}
	return m.settled()
}

// Start is the state a machine starts in: cfg's machine settled with every external feed restored and, where cfg.State
// holds computer powered on, that computer powered on, with cfg.State laid over it. A region cfg.State holds at another
// value than the settle gives is ErrMidBoot, but for the boot progress of a computer it holds off. It also returns the
// regions neither the settle nor cfg.State moved, each at its start. computer may be empty. A config with no hardware is
// ErrConfig. A choice staged in cfg.State stays so, and the active one alone says whether a computer is halted.
func Start(cfg Config, computer string) (map[statekey.Key]Value, []statekey.Key, error) {
	if cfg.Hardware == nil {
		return nil, nil, ErrConfig
	}
	op := Source{Kind: Operator}
	var acts []Command
	for _, id := range slices.Sorted(maps.Keys(cfg.Hardware.Power.Sources)) {
		if cfg.Hardware.Power.Sources[id].External {
			acts = append(acts, Command{From: op, Act: Feed{Feed: id, On: true}})
		}
	}
	if on := cfg.State[statekey.Region(computer, statekey.PowerRegion)]; computer != "" && on.Text == statekey.PowerOn {
		acts = append(acts, Command{From: op, Act: Power{Computer: computer, Op: On}})
	}
	// What is staged of a choice has met no reset yet, so the feeds and the power-on that settle the machine must not realise it.
	settling := cfg
	settling.State = maps.Clone(cfg.State)
	for id, c := range cfg.Hardware.Components {
		for name := range c.Choices {
			delete(settling.State, statekey.Slot(id, name, statekey.Pending))
			delete(settling.State, statekey.Slot(id, name, statekey.Passed))
		}
	}
	settled, untouched, err := Settle(settling, acts)
	if err != nil {
		return nil, nil, err
	}
	vals := maps.Clone(cfg.State)
	if vals == nil {
		vals = map[statekey.Key]Value{}
	}
	for k, v := range settled {
		was, bound := cfg.State[k]
		switch {
		case bound && was != v && stale(cfg.State, k):
			continue
		case bound && was != v:
			return nil, nil, ErrMidBoot
		}
		vals[k] = v
	}
	return vals, slices.DeleteFunc(untouched, func(k statekey.Key) bool { _, bound := cfg.State[k]; return bound }), nil
}

// stale says whether k is the boot progress of a computer state holds off: a BMC leaves the last boot's progress in
// place when the host goes off, so it is served as captured.
func stale(state map[statekey.Key]Value, k statekey.Key) bool {
	return k.Class() == statekey.RegionKey && k.Name() == statekey.BootProgress &&
		state[statekey.Region(k.Owner(), statekey.PowerRegion)].Text == statekey.PowerOff
}

// settled is the value of each region the machine holds and of each halt, and the regions no event changed.
func (m *Core) settled() (map[statekey.Key]Value, []statekey.Key, error) {
	m.flush()
	regions := append([]statekey.Key{statekey.UnitPower}, m.pl.regions...)
	out := make(map[statekey.Key]Value, len(regions))
	for _, k := range regions {
		out[k], _ = m.head.Value(k)
	}
	for id := range m.pl.runs { // a state that has a halted computer on is none without it
		if k := statekey.Region(id, statekey.Halted); m.head.text(k) != "" {
			out[k], _ = m.head.Value(k)
		}
	}
	moved := map[statekey.Key]bool{}
	for _, b := range m.pub.hist {
		for _, e := range b.Events {
			moved[e.Key] = true
		}
	}
	var still []statekey.Key
	for _, k := range regions {
		if !moved[k] {
			still = append(still, k)
		}
	}
	slices.Sort(still)
	return out, still, nil
}

// settleClock is the instant Settle has stepped to. A timer it hands out never fires: Settle takes the transitions due
// from the machine itself.
type settleClock struct{ now time.Time }

func (c *settleClock) Now() time.Time                              { return c.now }
func (c *settleClock) After(time.Duration) <-chan time.Time        { return nil }
func (c *settleClock) NewTimer(time.Duration) clock.Timer          { return idle{} }
func (c *settleClock) AfterFunc(time.Duration, func()) clock.Timer { return idle{} }
func (c *settleClock) NewTimerAt(time.Time) clock.Timer            { return idle{} }
func (c *settleClock) AfterFuncAt(time.Time, func()) clock.Timer   { return idle{} }

type idle struct{}

func (idle) C() <-chan time.Time { return nil }
func (idle) Stop() bool          { return false }

// Settled says whether the machine, as last published, has come to rest: no transition is scheduled, though an alarm may
// wait, and no computer whose host a backend runs is on, not halted, with its boot progress short of its end (boot complete,
// or the host's no-boot state). It also gives a channel closed at the machine's next change, shown or of its rest alone,
// which a caller waits on for the state to move; nil once the machine has stopped.
func (m *Core) Settled() (settled bool, changed <-chan struct{}) {
	m.pub.mu.Lock()
	defer m.pub.mu.Unlock()
	return m.pub.rest, m.pub.restMore
}

// moves says whether p is a transition of the machine, and no alarm that waits.
func (p pending) moves() bool { return p.Event != evAlarm }

// idle says whether no transition is scheduled.
func (m *Core) idle() bool { return !slices.ContainsFunc(m.sched.due, pending.moves) }

// atRest is the writer's own reading of the state it last published.
func (m *Core) atRest() bool {
	if !m.idle() {
		return false
	}
	for c, h := range m.hosts {
		if m.computers[c].att == nil {
			continue
		}
		at := m.head.text(statekey.Region(c, statekey.BootProgress))
		_, halted := m.head.Value(statekey.Region(c, statekey.Halted))
		ended := halted || at == h.Complete || h.NoBoot != "" && at == h.NoBoot
		if m.head.text(statekey.Region(c, statekey.PowerRegion)) == statekey.PowerOn && len(h.Post) > 0 && !ended {
			return false
		}
	}
	return true
}

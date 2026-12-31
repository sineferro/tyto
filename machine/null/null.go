// SPDX-License-Identifier: BSD-3-Clause

package null

import (
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

var _ machine.Machine = (*Machine)(nil)

// Machine holds the node clock and nothing else: a replay has no machine state.
type Machine struct{ clk clock.Clock }

// New returns a null machine on clk.
func New(clk clock.Clock) *Machine { return &Machine{clk: clk} }

// View fixes the instant it was taken.
func (m *Machine) View() machine.Instant { return view{m.clk.Now()} }

// Do changes nothing: the replay modes have no machine state to write, so every target is unknown.
func (m *Machine) Do(machine.Command) machine.Result { return machine.Result{Outcome: machine.Invalid} }

// Events has nothing to give, now or later, and has dropped nothing.
func (m *Machine) Events(uint64) ([]machine.Batch, <-chan struct{}, bool) { return nil, nil, true }

// ClockAt is none: there is no computer.
func (m *Machine) ClockAt(string, time.Time) time.Duration { return 0 }

// LastChange is none: nothing changes.
func (m *Machine) LastChange(statekey.Key) uint64 { return 0 }

type view struct{ now time.Time }

func (s view) Now() time.Time { return s.now }
func (s view) Seq() uint64    { return 0 }

func (view) Alarms() []machine.Alarm  { return nil }
func (view) Standing() []statekey.Key { return nil }

// Value holds no key.
func (view) Value(statekey.Key) (machine.Value, bool) { return machine.Value{}, false }

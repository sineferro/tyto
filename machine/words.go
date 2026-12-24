// SPDX-License-Identifier: BSD-3-Clause

package machine

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/machine/fw"
)

// The words of a hardware file the machine transitions on. A hardware file naming any other is no configuration.
var (
	// eventWords are the parent events a statechart takes, and the events a guard gates.
	eventWords = platform.Events
	// requestWords are the events a constraint may gate.
	requestWords = []string{"power-on", "power-off", string(HostReset), string(DCCycle), string(ACCycle)}
	// resetClassWords are the classes a firmware rule's realisedBy may name.
	resetClassWords = []string{fw.HostReset, fw.DCCycle, fw.ACCycle, fw.ControllerReset, fw.None}
)

// propagateWord is the parent action that passes the event to the part's children.
const propagateWord = "propagate"

// Why a hardware file is refused, in fixed words that quote none of it. New returns each wrapped in ErrConfig.
var (
	ErrEvent      = errors.New("a parent event or action no statechart takes")
	ErrResetClass = errors.New("a firmware rule realised by no reset class")
	ErrRequest    = errors.New("a power constraint for no request a computer makes")
	ErrOutcome    = errors.New("a firmware rule whose apply time or outcome is not well formed")
	// ErrUnreplaceable is a part a flash may leave dark whose serial nothing binds: no replace could bring it back.
	ErrUnreplaceable = errors.New("a part a flash may leave dark whose serial nothing binds")
	// ErrStandby is a chart that takes a controller's power by the host's: a controller sits on standby power, which only
	// the loss of AC takes.
	ErrStandby = errors.New("a chart that takes the host's power from a part holding a controller's own image")
	// ErrNeverReset is a counter reset on an event its part can never go through.
	ErrNeverReset = errors.New("a counter reset on an event its part never goes through")
	// ErrNeverCleared is a condition or a kept health ended by an event no part carrying a health goes through.
	ErrNeverCleared = errors.New("a health ended by an event no part carrying one goes through")
)

// hostWords are the events a computer sends its parts, and powerLoss those that end a part's apply.
var (
	hostWords = []string{"power-off", "standby", string(DCCycle), string(HostReset), "perst", "power-on"}
	powerLoss = []string{"ac-loss", string(ACCycle), "power-off", "standby", string(DCCycle)}
)

// fromHost is what part takes of the events a computer sends down the chart, as each part above it passes them on.
func fromHost(hw *platform.Hardware, part string, depth int) []string {
	ch, ok := hw.Statechart[part]
	if !ok || depth > len(hw.Statechart) {
		return nil
	}
	sent := hostWords
	if _, computer := hw.Computers[ch.Parent]; !computer {
		sent = fromHost(hw, ch.Parent, depth+1)
	}
	return passedOn(ch.ParentEvents, sent)
}

// passedOn is what a part makes of the events in sent, as its chart maps those it takes from its parent.
func passedOn(acts map[string]string, sent []string) []string {
	var out []string
	for _, ev := range sent {
		act, ok := acts[ev]
		if !ok {
			continue
		}
		if act != propagateWord {
			ev = act
		}
		out = append(out, ev)
	}
	return out
}

// chartRegions are the regions a statechart may hold.
var chartRegions = []string{PowerRegion, BootProgress, activation}

// checkWords refuses the words of hw the machine does not take.
func checkWords(hw *platform.Hardware) error {
	for _, k := range slices.Sorted(maps.Keys(hw.FirmwareRules)) {
		if !slices.Contains(resetClassWords, hw.FirmwareRules[k].RealisedBy) {
			return fmt.Errorf("%w: %w", ErrConfig, ErrResetClass)
		}
		if r := hw.FirmwareRules[k]; !r.Check() || !savable(r.Recovery) {
			return fmt.Errorf("%w: %w", ErrConfig, ErrOutcome)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(hw.Statechart)) {
		for ev, act := range hw.Statechart[id].ParentEvents {
			if !slices.Contains(eventWords, ev) || act != propagateWord && !slices.Contains(eventWords, act) {
				return fmt.Errorf("%w: %w", ErrConfig, ErrEvent)
			}
		}
	}
	for _, ctl := range slices.Sorted(maps.Keys(hw.Wiring)) {
		for _, part := range fw.Own(hw, ctl) {
			if slices.ContainsFunc(fromHost(hw, part, 0), func(ev string) bool { return slices.Contains(powerLoss, ev) }) {
				return fmt.Errorf("%w: %w", ErrConfig, ErrStandby)
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(hw.Power.Constraints)) {
		if !slices.Contains(requestWords, hw.Power.Constraints[id].For) {
			return fmt.Errorf("%w: %w", ErrConfig, ErrRequest)
		}
	}
	return nil
}

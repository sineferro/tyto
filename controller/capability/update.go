// SPDX-License-Identifier: BSD-3-Clause

package capability

import (
	"cmp"
	"encoding/hex"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/fw"
)

// What an update service has where its set says nothing: the most bytes of an image, how long a fetch may take, and where
// Tasks are created and of what type.
const (
	defaultMaxImage       = 256 << 20
	defaultFetchLimit     = 2 * time.Minute
	defaultTaskCollection = "/redfish/v1/TaskService/Tasks"
	defaultTaskType       = "#Task.v1_4_3.Task"
)

// buildUpdate takes the firmware images pushed to the update service, or fetched from the address a SimpleUpdate names:
// what a digest names is the tree's images or the ledger's expectations, and what it sets lands in the pending slots
// of the parts the controller flashes.
func buildUpdate(s *Set, b *building, caps platform.Capabilities) error {
	p, ctx := caps.FirmwareUpdate, b.ctx
	if ctx.Ledger == nil || ctx.Hardware == nil {
		return ErrConfig
	}
	u := &update.Config{Ledger: ctx.Ledger, MaxImage: cmp.Or(p.MaxImage, defaultMaxImage),
		Collection: cmp.Or(p.Task.Collection, defaultTaskCollection), Type: cmp.Or(p.Task.Type, defaultTaskType),
		Mismatch: p.Mismatch, Busy: p.Busy, TooLarge: p.TooLarge, Targets: p.Targets,
		Refusals: map[string]update.Refusal{}, Catalogue: map[[32]byte]update.Image{}}
	if p.Fetch != nil {
		u.Fetch = &update.Fetch{Protocols: slices.Clone(p.Fetch.Protocols),
			Limit: cmp.Or(p.Fetch.Limit, defaultFetchLimit)}
		u.FetchFailed = p.FetchFailed
	}
	for name, r := range p.Refusals {
		var out update.Refusal
		if r.Now != nil {
			out.Now = &profile.Refusal{Status: r.Now.Status, Form: r.Now.Form, Message: r.Now.Message}
		}
		if r.Task != nil {
			out.Task = &update.TaskEnd{Phase: r.Task.Phase, Messages: slices.Clone(r.Task.Messages)}
		}
		u.Refusals[name] = out
	}
	for _, e := range ctx.Images {
		var sum [32]byte
		if n, err := hex.Decode(sum[:], []byte(e.SHA256)); err != nil || n != len(sum) {
			return ErrConfig
		}
		u.Catalogue[sum] = update.Image{Sets: maps.Clone(e.Sets), Refuse: e.Refuse}
	}
	u.Says = saying(ctx.Source, p)
	hw, id := ctx.Hardware, ctx.ID
	if ph := p.Phases; ph != nil {
		u.Phases = &update.Phases{Transfer: slices.Clone(ph.Transfer.Messages), Activate: slices.Clone(ph.Activate.Messages),
			ActivateState: ph.Activate.State,
			Verify:        update.PhaseTime{For: ph.Verify.For, Messages: slices.Clone(ph.Verify.Messages)},
			Apply:         update.PhaseTime{For: ph.Apply.For, Messages: slices.Clone(ph.Apply.Messages)},
			LockReset:     slices.Contains(p.Lock, "manager-reset"), LockWrites: slices.Contains(p.Lock, "writes"),
			TaskAtApply: p.Task.Completes == platform.CompletesApplied}
		u.Rule = func(component, firmware string) update.FlashRule {
			r, _ := hw.FirmwareRule(component, firmware)
			by := machine.Reset{Class: machine.ResetClass(ph.Activate.Reset(r.RealisedBy))}
			switch by.Class {
			case "":
			case machine.ControllerReset:
				by.Target = id
			default:
				by.Target = hw.Wiring[id].Power
			}
			return update.FlashRule{Apply: r.ApplyFor, Recovery: r.Recovery, Reset: by}
		}
	}
	u.Flashes = func(sl update.Slot) bool { return slices.Contains(fw.Reported(hw, id), fw.Slot(sl)) }
	u.Slots = func(sets map[string]string) []machine.WriteSlot {
		flashed := fw.Reported(hw, id)
		var out []machine.WriteSlot
		for sl, v := range fw.Versions(hw, sets) {
			if slices.Contains(flashed, sl) {
				out = append(out, machine.WriteSlot{Component: sl.Component, Firmware: sl.Firmware, Slot: "pending", Version: v})
			}
		}
		slices.SortFunc(out, func(a, b machine.WriteSlot) int {
			return cmp.Or(strings.Compare(a.Component, b.Component), strings.Compare(a.Firmware, b.Firmware))
		})
		return out
	}
	if st := ctx.Steps; st != nil {
		u.Blocked = st.Refusal
		u.Follows = func(snap machine.Instant, writes []machine.WriteSlot) bool {
			active, after := Held(hw, snap, writes)
			return fw.Allowed(hw, st, ctx.Bundles, ctx.Bundle, active, after)
		}
	}
	s.update = u
	return nil
}

// Held are the versions the slots of the hardware hold, and those they hold once everything staged is realised and
// writes with it: an image being applied or pending in place of the active one, and the versions the writes give over
// them.
func Held(hw *platform.Hardware, snap machine.Instant, writes []machine.WriteSlot) (active, after map[fw.Slot]string) {
	active, after = map[fw.Slot]string{}, map[fw.Slot]string{}
	for id, c := range hw.Components {
		for _, f := range c.Firmware {
			s := fw.Slot{Component: id, Firmware: f}
			for _, slot := range []string{statekey.Active, statekey.Pending, statekey.Applying} {
				if v, ok := snap.Value(statekey.Slot(id, f, slot)); ok && v.Validity == machine.Valid {
					after[s] = v.Text
					if slot == statekey.Active {
						active[s] = v.Text
					}
				}
			}
		}
	}
	for _, w := range writes {
		after[fw.Slot{Component: w.Component, Firmware: w.Firmware}] = w.Version
	}
	return active, after
}

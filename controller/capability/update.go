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
		Payload:  p.Task.Payload,
		Mismatch: p.Mismatch, Busy: p.Busy, TooLarge: p.TooLarge, Targets: p.Targets,
		Refusals: map[string]update.Refusal{}, Catalogue: map[[32]byte]update.Image{}}
	u.Monitors.Before, u.Monitors.After = p.Task.Monitor()
	if p.Fetch != nil {
		u.Fetch = &update.Fetch{Protocols: slices.Clone(p.Fetch.Protocols), MaxImage: p.Fetch.MaxImage,
			Limit: cmp.Or(p.Fetch.Limit, defaultFetchLimit), Background: p.Fetch.Background}
		u.FetchFailed = p.FetchFailed
	}
	for stated, names := range p.TargetFirmware {
		target, err := b.resolved(stated)
		if err != nil {
			return err
		}
		// Two forms may name one target, and which of its firmware came first would be by chance.
		if _, twice := u.Stands[target]; twice {
			return ErrConfig
		}
		if u.Stands == nil {
			u.Stands = map[string][]update.Slot{}
		}
		for _, n := range names {
			part, firmware, _ := strings.Cut(n, ".")
			u.Stands[target] = append(u.Stands[target], update.Slot{Component: part, Firmware: firmware})
		}
	}
	for name, r := range p.Refusals {
		var out update.Refusal
		if r.Now != nil {
			out.Now = &profile.Refusal{Status: r.Now.Status, Form: r.Now.Form, Message: r.Now.Message}
			out.Args = r.Now.MessageArgs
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
		img := update.Image{Sets: maps.Clone(e.Sets), Refuse: e.Refuse}
		if e.Size != nil {
			img.Size = *e.Size
		}
		u.Catalogue[sum] = img
	}
	u.Says = saying(ctx.Source, p)
	s.remarks = append(s.remarks, unsaid(p, u.Says)...)
	hw, id := ctx.Hardware, ctx.ID
	for _, q := range p.Requires {
		g, err := hw.Guard(q.That)
		if err != nil {
			return ErrConfig
		}
		u.Requires = append(u.Requires, update.Requirement{That: g, Refusal: q.Refusal})
	}
	c := hw.Wiring[id].Power
	if in := hw.Hosts[c].Install; in != nil {
		u.Installs = update.Installs{Computer: c, Part: in.Part, For: in.For}
	}
	if ph := p.Phases; ph != nil {
		u.Phases = &update.Phases{Transfer: slices.Clone(ph.Transfer.Messages), Activate: slices.Clone(ph.Activate.Messages),
			ActivateState: ph.Activate.State,
			Verify:        update.PhaseTime{For: ph.Verify.For, Messages: slices.Clone(ph.Verify.Messages)},
			Apply:         update.PhaseTime{For: ph.Apply.For, Messages: slices.Clone(ph.Apply.Messages)},
			LockReset:     slices.Contains(p.Lock, "manager-reset"), LockWrites: slices.Contains(p.Lock, "writes"),
			TaskAtApply:    p.Task.Completes == platform.CompletesApplied,
			TaskAtTransfer: p.Task.Completes == platform.CompletesTransferred}
	}
	u.Rule = func(component, firmware string) update.FlashRule {
		r, _ := hw.FirmwareRule(component, firmware)
		var by machine.Reset
		if p.Phases != nil {
			by.Class = machine.ResetClass(p.Phases.Activate.Reset(r.RealisedBy))
		}
		switch by.Class {
		case "":
		case machine.ControllerReset:
			by.Target = id
		default:
			by.Target = hw.Wiring[id].Power
		}
		return update.FlashRule{Apply: r.ApplyFor, Recovery: r.Recovery, Reset: by}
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

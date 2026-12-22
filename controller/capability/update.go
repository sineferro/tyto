// SPDX-License-Identifier: BSD-3-Clause

package capability

import (
	"cmp"
	"encoding/hex"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/fw"
	"github.com/sineferro/tyto/platform"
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
	u := &controller.Update{Ledger: ctx.Ledger, MaxImage: p.MaxImage, Collection: p.Task.Collection, Type: p.Task.Type,
		Mismatch: p.Mismatch, Busy: p.Busy, TooLarge: p.TooLarge, Refusals: map[string]controller.UpdateRefusal{},
		Catalogue: map[[32]byte]controller.Image{}}
	u.MaxImage = cmp.Or(u.MaxImage, defaultMaxImage)
	u.Collection = cmp.Or(u.Collection, defaultTaskCollection)
	u.Type = cmp.Or(u.Type, defaultTaskType)
	if p.Fetch != nil {
		u.Fetch = &controller.Fetch{Protocols: slices.Clone(p.Fetch.Protocols),
			Limit: cmp.Or(p.Fetch.Limit, defaultFetchLimit)}
		u.FetchFailed = p.FetchFailed
	}
	u.Targets = p.Targets
	for name, r := range p.Refusals {
		out := controller.UpdateRefusal{Now: r.Now}
		if r.Task != nil {
			out.Task = &controller.TaskEnd{Phase: r.Task.Phase, Messages: slices.Clone(r.Task.Messages)}
		}
		u.Refusals[name] = out
	}
	for _, e := range ctx.Images {
		var sum [32]byte
		if n, err := hex.Decode(sum[:], []byte(e.SHA256)); err != nil || n != len(sum) {
			return ErrConfig
		}
		u.Catalogue[sum] = controller.Image{Sets: maps.Clone(e.Sets), Refuse: e.Refuse}
	}
	hw, id := ctx.Hardware, ctx.ID
	if ph := p.Phases; ph != nil {
		u.Phases = &controller.Phases{Transfer: slices.Clone(ph.Transfer.Messages), Activate: slices.Clone(ph.Activate.Messages),
			Verify:    controller.PhaseTime{For: ph.Verify.For, Messages: slices.Clone(ph.Verify.Messages)},
			Apply:     controller.PhaseTime{For: ph.Apply.For, Messages: slices.Clone(ph.Apply.Messages)},
			LockReset: slices.Contains(p.Lock, "manager-reset"), LockWrites: slices.Contains(p.Lock, "writes")}
		u.Rule = func(component, firmware string) controller.FlashRule {
			r := fw.Rule(hw, component, firmware)
			return controller.FlashRule{Apply: r.ApplyFor, Recovery: r.Recovery}
		}
	}
	u.Slots = func(sets map[string]string) []machine.WriteSlot {
		flashed := map[fw.Slot]bool{}
		for _, sl := range fw.Reported(hw, id) {
			flashed[sl] = true
		}
		var out []machine.WriteSlot
		for sl, v := range fw.Versions(hw, sets) {
			if flashed[sl] {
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
			for _, slot := range []string{machine.Active, machine.Pending, machine.Applying} {
				if v, ok := snap.Value(machine.Slot(id, f, slot)); ok && v.Validity == machine.Valid {
					after[s] = v.Text
					if slot == machine.Active {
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

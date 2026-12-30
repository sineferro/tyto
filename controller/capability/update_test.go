// SPDX-License-Identifier: BSD-3-Clause

package capability_test

import (
	"errors"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/capability"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/machine"
)

func TestFirmwareUpdate(t *testing.T) {
	t.Run("the update a set gives", func(t *testing.T) {
		machines.Each(t, []string{"firmware-update"}, func(t *testing.T, m *machines.M) {
			b := bmcOf(t, m)
			u := b.set.Writes(controller.Writes{}).Update
			if u == nil {
				t.Fatal("a set that names the capability gives no update")
			}
			if u.Phases != nil { // the card's, whose firmware is its own
				return
			}
			if u.MaxImage != 1<<20 || u.Collection != capability.DefaultTaskCollection || u.Type != capability.DefaultTaskType {
				t.Errorf("the update is %d bytes into %s of %s, want the set's bound and the defaults", u.MaxImage, u.Collection,
					u.Type)
			}
			images := m.PlatformAt(t, m.Bundles(t)[0]).Images.Entries
			if len(images) == 0 || len(u.Catalogue) != len(images) || u.Mismatch != "unknown-image" ||
				u.Refusals["bad-image"].Now == nil ||
				u.Refusals["unknown-image"].Task == nil {
				t.Errorf("the update holds %d images and the forms %+v, want the tree's", len(u.Catalogue), u.Refusals)
			}
			want := []machine.WriteSlot{{Component: "bios", Firmware: "fw", Slot: "pending", Version: "3.1"},
				{Component: "bmc", Firmware: "image", Slot: "pending", Version: "2.0"}}
			got := u.Slots(map[string]string{"bmc.image": "2.0", "bios.fw": "3.1", "board.fw": "9", "bmc.nothing": "1"})
			if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
				t.Errorf("the pending slots are %+v, want %+v: the parts the controller flashes, in order", got, want)
			}
			if got := u.Slots(map[string]string{"board.fw": "9"}); len(got) != 0 {
				t.Errorf("a version for a part no wiring flashes writes %+v, want none", got)
			}
			for sl, want := range map[update.Slot]bool{{Component: "bios", Firmware: "fw"}: true,
				{Component: "board", Firmware: "fw"}: false, {Component: "bios", Firmware: "mode"}: false} {
				if got := u.Flashes(sl); got != want {
					t.Errorf("the controller flashes %+v: %v, want %v", sl, got, want)
				}
			}
		})
	})
	t.Run("a set with nothing to run an update over is refused", func(t *testing.T) {
		caps := platform.Capabilities{FirmwareUpdate: &platform.FirmwareUpdate{}}
		for name, ctx := range map[string]capability.Context{"no ledger": {Hardware: &platform.Hardware{}},
			"no hardware": {Ledger: update.NewLedger()}} {
			if _, err := capability.New(ctx, caps); !errors.Is(err, capability.ErrConfig) {
				t.Errorf("New with %s = %v, want ErrConfig", name, err)
			}
		}
	})
	t.Run("the update the card's set gives: answered before its fetch, done as its image has arrived, taken while its link is on",
		func(t *testing.T) {
			m := machines.Named(t, "card")
			u := bmcOf(t, m).set.Writes(controller.Writes{}).Update
			want := []update.Requirement{{That: platform.Guard{Key: "card.link.active", Equal: true, Word: "true"},
				Refusal: "link-off"}}
			if !u.Fetch.Background || !u.Phases.TaskAtTransfer || u.Phases.TaskAtApply || !slices.Equal(u.Requires, want) ||
				u.Installs != (update.Installs{Computer: "host", Part: "disk", For: 5 * time.Minute}) {
				t.Errorf("the update is %+v with the fetch %+v and the phases %+v", u, u.Fetch, u.Phases)
			}
			if size := m.PlatformAt(t, m.Bundles(t)[0]).Images.Entries[0].Size; !slices.Equal(u.Sizes(), []int64{*size}) {
				t.Errorf("its images are of the sizes %d, want the tree's, %d", u.Sizes(), *size)
			}
		})
	t.Run("the update the card's set gives has a target stand for all that its image sets", func(t *testing.T) {
		u := bmcOf(t, machines.Named(t, "card")).set.Writes(controller.Writes{}).Update
		want := map[string][]update.Slot{"/redfish/v1/UpdateService/FirmwareInventory/OS": {{Component: "disk", Firmware: "os"},
			{Component: "disk", Firmware: "loader"}, {Component: "card", Firmware: "nic"}}}
		no := u.Refusals["not-a-target"]
		if no.Now == nil || no.Now.Message != "ResourceNotFound" || !slices.Equal(no.Args, []string{"Firmware", "target"}) {
			t.Errorf("a target that is none is refused as %+v, want not found of its arguments", no)
		}
		if !reflect.DeepEqual(u.Stands, want) || u.Targets != "not-a-target" {
			t.Errorf("the targets stand for %v and are refused as %q, want %v", u.Stands, u.Targets, want)
		}
	})
	t.Run("a target stated by the system or the manager is the capture's own", func(t *testing.T) {
		ctx := over(capture())
		ctx.Hardware, ctx.Ledger = &platform.Hardware{}, update.NewLedger()
		at := built(t, ctx, platform.Capabilities{FirmwareUpdate: &platform.FirmwareUpdate{
			TargetFirmware: map[string]platform.FirmwareNames{"{system}/F": {"disk.os"}, "/redfish/v1/F": {"disk.os"}}}})
		want := []string{"/redfish/v1/F", sysAt + "/F"}
		if got := slices.Sorted(maps.Keys(at.Writes(controller.Writes{}).Update.Stands)); !slices.Equal(got, want) {
			t.Errorf("the targets are %q, want %q", got, want)
		}
		for name, c := range map[string]struct {
			system string
			stated map[string]platform.FirmwareNames
		}{
			"a target by a system where there is none": {"", map[string]platform.FirmwareNames{"{system}/F": {"disk.os"}}},
			"two that are one path": {sysAt, map[string]platform.FirmwareNames{"{system}/F": {"disk.os"},
				sysAt + "/F": {"disk.loader"}}},
		} {
			ctx.System = c.system
			_, err := capability.New(ctx, platform.Capabilities{
				FirmwareUpdate: &platform.FirmwareUpdate{TargetFirmware: c.stated}})
			if !errors.Is(err, capability.ErrConfig) {
				t.Errorf("%s: New = %v, want it refused", name, err)
			}
		}
	})
	t.Run("a set that states none of that gives none of it", func(t *testing.T) {
		u := bmcOf(t, machines.Named(t, "update")).set.Writes(controller.Writes{}).Update
		if u.Fetch.Background || u.Requires != nil || u.Installs != (update.Installs{}) {
			t.Errorf("the update is %+v with the fetch %+v", u, u.Fetch)
		}
		ctx := capability.Context{Hardware: &platform.Hardware{}, Ledger: update.NewLedger()}
		for _, completes := range []string{"", platform.CompletesApplied} {
			s, err := capability.New(ctx, platform.Capabilities{FirmwareUpdate: &platform.FirmwareUpdate{
				Phases: &platform.PhaseSet{}, Task: platform.UpdateTask{Completes: completes}}})
			if err != nil {
				t.Fatal(err)
			}
			if ph := s.Writes(controller.Writes{}).Update.Phases; ph.TaskAtTransfer || ph.TaskAtApply != (completes != "") {
				t.Errorf("a Task that completes %q gives %+v", completes, ph)
			}
		}
	})
	t.Run("a set that requires what its hardware cannot hold is refused", func(t *testing.T) {
		ctx := capability.Context{Hardware: &platform.Hardware{}, Ledger: update.NewLedger()}
		_, err := capability.New(ctx, platform.Capabilities{FirmwareUpdate: &platform.FirmwareUpdate{
			Requires: []platform.UpdateRequirement{{That: "mirror(card.link.active) == true", Refusal: "off"}}}})
		if !errors.Is(err, capability.ErrConfig) {
			t.Errorf("New = %v, want ErrConfig", err)
		}
	})
	t.Run("a set that names no bound, task or type takes the defaults", func(t *testing.T) {
		ctx := capability.Context{Hardware: &platform.Hardware{}, Ledger: update.NewLedger()}
		s, err := capability.New(ctx, platform.Capabilities{FirmwareUpdate: &platform.FirmwareUpdate{}})
		if err != nil {
			t.Fatal(err)
		}
		u := s.Writes(controller.Writes{}).Update
		if u.MaxImage != capability.DefaultMaxImage || u.Collection != capability.DefaultTaskCollection ||
			u.Type != capability.DefaultTaskType {
			t.Errorf("the update is %d bytes into %s of %s, want the defaults", u.MaxImage, u.Collection, u.Type)
		}
		if u.Payload != "" || u.Monitors != (update.Monitors{}) {
			t.Errorf("its Tasks show the request as %q and monitors at %q, want neither", u.Payload, u.Monitors)
		}
	})
	t.Run("a set that states what its Tasks show gives it", func(t *testing.T) {
		ctx := capability.Context{Hardware: &platform.Hardware{}, Ledger: update.NewLedger()}
		s, err := capability.New(ctx, platform.Capabilities{FirmwareUpdate: &platform.FirmwareUpdate{
			Task: platform.UpdateTask{Payload: platform.PayloadHidden, Monitors: "/redfish/v1/M/{id}/X"}}})
		if err != nil {
			t.Fatal(err)
		}
		if u := s.Writes(controller.Writes{}).Update; u.Payload != platform.PayloadHidden ||
			u.Monitors != (update.Monitors{Before: "/redfish/v1/M/", After: "/X"}) {
			t.Errorf("its Tasks show the request as %q and monitors at %q, want those stated", u.Payload, u.Monitors)
		}
	})
	t.Run("a set that states phases gives them and the rule of each firmware", func(t *testing.T) {
		hw := &platform.Hardware{
			Components: map[string]platform.Component{"bios": {Kind: "bios", Firmware: []string{"fw"}},
				"gpu1": {Kind: "gpu", Class: "x", Firmware: []string{"fw"}}, "bmc1": {Kind: "bmc", Firmware: []string{"image"}}},
			Wiring: map[string]platform.Wiring{"bmc": {Power: "host", Flash: []string{"bios", "gpu1", "bmc1"}}},
			FirmwareRules: map[string]platform.FirmwareRule{"bios.fw": {RealisedBy: "host-reset", ApplyFor: time.Minute,
				Interrupted: platform.Recovery, Recovery: "BOOT-1"}, "gpu/x.fw": {RealisedBy: "ac-cycle"},
				"gpu.fw": {RealisedBy: "ac-cycle", ApplyFor: time.Hour}, "bmc.image": {RealisedBy: "controller-reset"}},
		}
		phases := &platform.PhaseSet{Transfer: platform.TransferPhase{Messages: []string{"T.1"}},
			Verify: platform.VerifyPhase{For: 10 * time.Second, Messages: []string{"V.1"}},
			Apply:  platform.ApplyPhase{For: 2 * time.Minute},
			Activate: platform.ActivatePhase{Messages: []string{"W.1"}, State: "Pending",
				Resets: []string{"controller-reset", "dc-cycle"}}}
		ctx := capability.Context{ID: "bmc", Hardware: hw, Ledger: update.NewLedger()}
		on, err := capability.New(ctx, platform.Capabilities{FirmwareUpdate: &platform.FirmwareUpdate{Phases: phases}})
		if err != nil {
			t.Fatal(err)
		}
		u := on.Writes(controller.Writes{}).Update
		want := update.Phases{Transfer: []string{"T.1"}, Verify: update.PhaseTime{For: 10 * time.Second,
			Messages: []string{"V.1"}}, Apply: update.PhaseTime{For: 2 * time.Minute}, Activate: []string{"W.1"},
			ActivateState: "Pending"}
		if u.Phases == nil || !slices.Equal(u.Phases.Transfer, want.Transfer) || u.Phases.Verify.For != want.Verify.For ||
			!slices.Equal(u.Phases.Verify.Messages, want.Verify.Messages) || u.Phases.Apply.For != want.Apply.For ||
			!slices.Equal(u.Phases.Activate, want.Activate) || u.Phases.ActivateState != want.ActivateState {
			t.Errorf("the phases are %+v, want %+v", u.Phases, want)
		}
		for _, c := range []struct {
			part, firmware string
			want           update.FlashRule
		}{
			{"bios", "fw", update.FlashRule{Apply: time.Minute, Recovery: "BOOT-1",
				Reset: machine.Reset{Target: "host", Class: machine.DCCycle}}},
			{"gpu1", "fw", update.FlashRule{}},
			{"nic1", "fw", update.FlashRule{}},
			{"bmc1", "image", update.FlashRule{Reset: machine.Reset{Target: "bmc", Class: machine.ControllerReset}}},
		} {
			if got := u.Rule(c.part, c.firmware); got != c.want {
				t.Errorf("the rule of %s %s is %+v, want %+v", c.part, c.firmware, got, c.want)
			}
		}
		if u.Phases.LockReset || u.Phases.LockWrites {
			t.Errorf("a set that states no lock locks %+v", u.Phases)
		}
		for _, lock := range [][]string{{"manager-reset"}, {"writes"}, {"writes", "manager-reset"}} {
			locked, err := capability.New(ctx, platform.Capabilities{FirmwareUpdate: &platform.FirmwareUpdate{Phases: phases,
				Lock: lock, Busy: "busy", Refusals: map[string]platform.UpdateRefusal{"busy": {Now: &platform.UpdateAnswer{
					Status: 409, Form: profile.Redfish, Message: "ResourceInUse"}}}}})
			if err != nil {
				t.Fatal(err)
			}
			ph := locked.Writes(controller.Writes{}).Update.Phases
			if ph.LockReset != slices.Contains(lock, "manager-reset") || ph.LockWrites != slices.Contains(lock, "writes") {
				t.Errorf("the lock %v gives %+v", lock, ph)
			}
		}
		off, err := capability.New(ctx, platform.Capabilities{FirmwareUpdate: &platform.FirmwareUpdate{}})
		if err != nil {
			t.Fatal(err)
		}
		if got := off.Writes(controller.Writes{}).Update.Phases; got != nil {
			t.Errorf("a set that states no phases gives %+v", got)
		}
		if got, want := off.Writes(controller.Writes{}).Update.Rule("bios", "fw"),
			(update.FlashRule{Apply: time.Minute, Recovery: "BOOT-1"}); got != want {
			t.Errorf("with no phases the rule is %+v, want %+v, with no reset", got, want)
		}
	})
	t.Run("a set that names a fetch gives it, with its limit by default", func(t *testing.T) {
		ctx := capability.Context{Source: capture(), Hardware: &platform.Hardware{}, Ledger: update.NewLedger()}
		for name, c := range map[string]struct {
			fetch  *platform.UpdateFetch
			limit  time.Duration
			failed string
		}{
			"none":        {nil, 0, ""},
			"the default": {&platform.UpdateFetch{Protocols: []string{"HTTPS"}}, capability.DefaultFetchLimit, ""},
			"a limit stated": {&platform.UpdateFetch{Protocols: []string{"HTTP", "HTTPS"}, Limit: time.Minute, MaxImage: 7},
				time.Minute, "bad"},
		} {
			bad := map[string]platform.UpdateRefusal{"bad": {Task: &platform.TaskRefusal{Phase: "verify"}}}
			s, err := capability.New(ctx, platform.Capabilities{FirmwareUpdate: &platform.FirmwareUpdate{Fetch: c.fetch,
				FetchFailed: c.failed, Refusals: bad}})
			if err != nil {
				t.Fatal(err)
			}
			if got := s.Writes(controller.Writes{}).Update.FetchFailed; got != c.failed {
				t.Errorf("%s: the failure form is %q, want %q", name, got, c.failed)
			}
			f := s.Writes(controller.Writes{}).Update.Fetch
			switch {
			case c.fetch == nil && f != nil:
				t.Errorf("%s: a fetch %+v where none is stated", name, f)
			case c.fetch != nil && (f == nil || f.Limit != c.limit || f.MaxImage != c.fetch.MaxImage ||
				!slices.Equal(f.Protocols, c.fetch.Protocols)):
				t.Errorf("%s: the fetch is %+v, want that of %+v with a limit of %v", name, f, *c.fetch, c.limit)
			}
		}
	})
	t.Run("a set that states how it treats an update's targets gives that form, and one that states nothing none",
		func(t *testing.T) {
			ctx := capability.Context{Hardware: &platform.Hardware{}, Ledger: update.NewLedger()}
			bad := map[string]platform.UpdateRefusal{"not-flashed": {Now: &platform.UpdateAnswer{Status: 400}}}
			for _, want := range []string{"not-flashed", ""} {
				s, err := capability.New(ctx, platform.Capabilities{FirmwareUpdate: &platform.FirmwareUpdate{Targets: want,
					Refusals: bad}})
				if err != nil {
					t.Fatal(err)
				}
				if got := s.Writes(controller.Writes{}).Update.Targets; got != want {
					t.Errorf("the update treats targets in the form %q, want %q", got, want)
				}
			}
		})
	t.Run("a set that names no update gives none", func(t *testing.T) {
		machines.Each(t, []string{"reset"}, func(t *testing.T, m *machines.M) {
			b := bmcOf(t, m)
			if b.caps.FirmwareUpdate == nil && b.set.Writes(controller.Writes{}).Update != nil {
				t.Error("a set that does not name the capability gives an update")
			}
		})
	})
}

// An image for several parts, of which the machine refuses one, is written to none, whichever comes first.
func TestUpdateIsTakenWhole(t *testing.T) {
	b := bmcOf(t, machines.Named(t, "update"))
	r := update.New(update.Controller{ID: "bmc", Machine: b.m, Clock: b.clk, Tell: func(at time.Time) time.Time { return at }},
		b.set.Writes(controller.Writes{}).Update)
	image := slot("bmc", "image", statekey.Pending, "new-9")
	push := func(writes ...machine.WriteSlot) machine.Result {
		_, res := r.Take(r.Begin("push", b.clk.Now()), update.Judgement{Writes: writes}, b.clk.Now())
		return res
	}
	b.m.Do(machine.Command{From: operator, Act: machine.Fault{Target: "bios", Name: statekey.FaultAbsent}})
	if res := push(image, slot("bios", "fw", statekey.Pending, "new-9")); res.Outcome != machine.Refused {
		t.Fatalf("an image for a part that is out and another = %+v, want it refused", res)
	}
	if got := b.mailbox(statekey.Slot("bmc", "image", statekey.Pending)); got != "" {
		t.Errorf("the refused image waits as %q in the part that is in, want nothing written", got)
	}
	if res := push(image); res.Outcome != machine.Applied {
		t.Fatalf("an image for the part that is in = %+v, want it taken", res)
	}
	if got := b.mailbox(statekey.Slot("bmc", "image", statekey.Pending)); got != "new-9" {
		t.Errorf("the image taken waits as %q, want new-9", got)
	}
}

// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"testing"

	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/platform"
)

func TestFound(t *testing.T) {
	var (
		slot    = machine.Slot("bios", "fw", machine.Active)
		emptied = machine.Region("host", machine.SettingsEmptied)
	)
	found := func(version string, valid bool) machine.Command {
		return cmd(bmc, machine.Found{Component: "bios", Firmware: "fw", Version: version, Valid: valid})
	}
	rig := func(t *testing.T) (*machine.Core, rigOpts) {
		t.Helper()
		hosts := none(machine.OSHonours)
		h := hosts["host"]
		h.SettingsPart, h.SettingsFirmware = "bios", "fw"
		hosts["host"] = h
		hw := rigHardware()
		hw.Wiring["sensing"] = platform.Wiring{Power: "host", Flash: []string{"gpu1"}}
		o := rigOpts{hw: hw, state: standby(), hosts: hosts}
		m := build(t, o)
		applied(t, m, cmd(operator, machine.WriteSlot{Component: "bios", Firmware: "fw", Slot: machine.Active, Version: "1.0"}),
			stageQuiet)
		return m, o
	}
	held := func(t *testing.T, m *machine.Core, want machine.Value) {
		t.Helper()
		if got, _ := m.View().Value(slot); got != want {
			t.Errorf("the active slot = %+v, want %+v", got, want)
		}
	}
	t.Run("another version lands, and empties the settings staged", func(t *testing.T) {
		m, o := rig(t)
		applied(t, m, found("2.0", true))
		held(t, m, valid("2.0"))
		if got := read(m.View(), quietStaged, emptied); len(got) != 1 || got[emptied] != valid("bios") {
			t.Errorf("after the image changed %+v, want the staged setting gone and the part recorded", got)
		}
		restoresInto(t, m, o, "a save after an image was found")
	})
	t.Run("the version the slot holds changes nothing", func(t *testing.T) {
		m, _ := rig(t)
		seq := m.View().Seq()
		applied(t, m, found("1.0", true))
		nothingPublished(t, m, seq, "the image the slot holds")
	})
	t.Run("an image that is not valid fails the slot, once", func(t *testing.T) {
		m, o := rig(t)
		applied(t, m, found("", false))
		held(t, m, machine.Value{Text: "1.0", Validity: machine.Failed})
		if got := read(m.View(), quietStaged, emptied); len(got) != 1 || got[emptied] != valid("bios") {
			t.Errorf("after the image failed %+v, want the staged setting gone and the part recorded", got)
		}
		restoresInto(t, m, o, "a save holding a failed image")
		seq := m.View().Seq()
		applied(t, m, found("", false))
		nothingPublished(t, m, seq, "an image still not valid")
		applied(t, m, found("1.0", true))
		held(t, m, valid("1.0"))
	})
	t.Run("a flash written again empties the settings staged, though the slot holds what was found", func(t *testing.T) {
		for _, version := range []string{"1.0", ""} {
			m, _ := rig(t)
			applied(t, m, found(version, version != ""))
			applied(t, m, stageQuiet)
			seq := m.View().Seq()
			applied(t, m, found(version, version != ""))
			nothingPublished(t, m, seq, "the flash as it was")
			applied(t, m, cmd(bmc, machine.Found{Component: "bios", Firmware: "fw", Version: version, Valid: version != "",
				Rewritten: true}))
			if got := read(m.View(), quietStaged, emptied); len(got) != 1 || got[emptied] != valid("bios") {
				t.Errorf("after the flash of %q was written again %+v, want the staged setting gone", version, got)
			}
		}
	})
	t.Run("whether it would be taken is asked without taking it", func(t *testing.T) {
		m, _ := rig(t)
		seq := m.View().Seq()
		if !m.Takes(found("2.0", true)) || m.Takes(cmd(operator, machine.Found{Component: "bios", Firmware: "fw"})) ||
			!m.Takes(cmd(bmc, machine.Power{Computer: "host", Op: machine.On})) {
			t.Error("Takes does not answer as Do would")
		}
		nothingPublished(t, m, seq, "asking what the machine takes")
		applied(t, m, cmd(operator, machine.Feed{Feed: "feed-a"}))
		if m.Takes(cmd(bmc, machine.Power{Computer: "host", Op: machine.On})) {
			t.Error("a power on with no AC would be taken")
		}
	})
	t.Run("a computer's parts are those below it and those flashed for it", func(t *testing.T) {
		m, _ := rig(t)
		for part, want := range map[string]bool{"bios": true, "gpu1": true, "psu1": false, "gone": false} {
			if got := m.PartOf("host", part); got != want {
				t.Errorf("PartOf(host, %s) = %t", part, got)
			}
		}
	})
	t.Run("only a controller that flashes the part tells it, with a version or none as the image is valid", func(t *testing.T) {
		m, _ := rig(t)
		seq := m.View().Seq()
		act := machine.Found{Component: "bios", Firmware: "fw", Version: "2.0", Valid: true}
		for _, from := range []machine.Source{operator, sched, guest} {
			if got := m.Do(cmd(from, act)); got.Outcome == machine.Applied {
				t.Errorf("Found from %+v = %+v, want it refused", from, got)
			}
		}
		for _, id := range []string{"sensing", "gone"} { // one that does not flash the part, and one not wired
			mustDo(t, m, cmd(machine.Source{Kind: machine.Controller, ID: id}, act), machine.Unreachable)
		}
		for _, bad := range []machine.Found{
			{Component: "gone", Firmware: "fw", Version: "2.0", Valid: true},
			{Component: "bios", Firmware: "other", Version: "2.0", Valid: true},
			{Component: "bios", Firmware: "fw", Valid: true},
			{Component: "bios", Firmware: "fw", Version: "2.0"},
		} {
			mustDo(t, m, cmd(bmc, bad), machine.Invalid)
		}
		nothingPublished(t, m, seq, "words the machine does not take")
		applied(t, m, cmd(operator, machine.Feed{Feed: "feed-a"}))
		if got := m.Do(found("2.0", true)); got.Outcome != machine.Refused {
			t.Errorf("Found from a controller with no AC = %+v", got)
		}
	})
}

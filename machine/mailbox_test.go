// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"bytes"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

var (
	bootOrder    = statekey.Region("host", statekey.BootEntries)
	consumed     = statekey.Region("host", statekey.BootConsumed)
	consumedNext = statekey.Region("host", statekey.BootConsumedNext)
	slot1        = statekey.Attached("host", "VirtualMedia1")
	slot2        = statekey.Attached("host", "VirtualMedia2")
	hung         = statekey.Faulted("host", statekey.FaultPostHang)
)

func order(entries ...string) machine.Command {
	return cmd(bmc, machine.BootOrder{Computer: "host", Entries: entries})
}

func attach(slot, image string) machine.Command {
	return cmd(bmc, machine.Media{Computer: "host", Slot: slot, Image: image})
}

func hang(state string) machine.Command {
	return cmd(operator, machine.Fault{Target: "host", Name: statekey.FaultPostHang, Arg: state})
}

func unhang() machine.Command {
	return cmd(operator, machine.Fault{Target: "host", Name: statekey.FaultPostHang, Clear: true})
}

// The boot order is mailbox state the firmware reads: a controller writes it whole, and boots keep it.
func TestBootOrder(t *testing.T) {
	t.Run("written whole, kept across a boot, cleared by an empty order", func(t *testing.T) {
		m, clk := driven(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
		mustDo(t, m, order("Boot0002", "Boot0001", "Boot0003"), machine.Applied)
		want := valid(`["Boot0002","Boot0001","Boot0003"]`)
		if got := read(m.View(), bootOrder); got[bootOrder] != want {
			t.Errorf("boot order %+v, want %+v", got, want)
		}
		booted(t, m, clk)
		if got := read(m.View(), bootOrder); got[bootOrder] != want {
			t.Errorf("boot order after a boot %+v, want %+v", got, want)
		}
		mustDo(t, m, order(), machine.Applied)
		if got := read(m.View(), bootOrder); len(got) != 0 {
			t.Errorf("boot order after an empty one %+v, want none", got)
		}
	})
	t.Run("an empty entry, an unknown computer or a controller not wired to it is refused", func(t *testing.T) {
		m := build(t, rigOpts{hw: twinHardware(), state: twinOff()})
		mustDo(t, m, order("Boot0001", ""), machine.Invalid)
		mustDo(t, m, cmd(bmc, machine.BootOrder{Computer: "nobody", Entries: []string{"Boot0001"}}), machine.Invalid)
		mustDo(t, m, cmd(armBMC, machine.BootOrder{Computer: "host", Entries: []string{"Boot0001"}}),
			machine.Unreachable)
		if got := read(m.View(), bootOrder); len(got) != 0 {
			t.Errorf("refused orders left %+v", got)
		}
	})
}

// A virtual media attachment is mailbox state: attached by image, detached by none, one per slot.
func TestMediaAttachment(t *testing.T) {
	t.Run("attached, kept across a boot, detached", func(t *testing.T) {
		m, clk := driven(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
		applied(t, m, attach("VirtualMedia1", "//share.example/iso/a.iso"),
			attach("VirtualMedia2", "http://images.example/b.iso"))
		want := map[statekey.Key]machine.Value{slot1: valid("//share.example/iso/a.iso"),
			slot2: valid("http://images.example/b.iso")}
		booted(t, m, clk)
		if got := read(m.View(), slot1, slot2); !maps.Equal(got, want) {
			t.Errorf("attachments %+v, want %+v", got, want)
		}
		mustDo(t, m, attach("VirtualMedia1", ""), machine.Applied)
		if got := read(m.View(), slot1, slot2); !maps.Equal(got, map[statekey.Key]machine.Value{slot2: want[slot2]}) {
			t.Errorf("after a detach %+v, want only the second slot", got)
		}
	})
	t.Run("a slot with no name, an unknown computer or a controller not wired to it is refused", func(t *testing.T) {
		m := build(t, rigOpts{hw: twinHardware(), state: twinOff()})
		mustDo(t, m, attach("", "x"), machine.Invalid)
		mustDo(t, m, cmd(bmc, machine.Media{Computer: "nobody", Slot: "VirtualMedia1", Image: "x"}), machine.Invalid)
		mustDo(t, m, cmd(armBMC, machine.Media{Computer: "host", Slot: "VirtualMedia1", Image: "x"}),
			machine.Unreachable)
		if got := read(m.View(), slot1); len(got) != 0 {
			t.Errorf("refused attachments left %+v", got)
		}
	})
	t.Run("more slots than a computer holds are refused", func(t *testing.T) {
		m := build(t, rigOpts{state: standby()})
		defer machine.SetMedia(2)()
		applied(t, m, attach("a", "x"), attach("b", "x"))
		mustDo(t, m, attach("c", "x"), machine.Invalid)
		mustDo(t, m, attach("a", "y"), machine.Applied)
	})
}

// Boot complete records the target it consumed, and for a next-boot target the entry it named, whatever the
// request's persistence.
func TestConsumedTarget(t *testing.T) {
	for _, c := range []struct {
		name, target, next string
		continuous         bool
	}{{"once", "Pxe", "", false}, {"next entry", "UefiBootNext", "Boot0002", false}, {"continuous", "Hdd", "", true}} {
		t.Run(c.name, func(t *testing.T) {
			m, clk := driven(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
			applied(t, m, bootReq("Cd", "", false), hostOn)
			clk.Advance(2 * time.Second)
			if got := read(m.View(), consumed); len(got) != 0 {
				t.Errorf("a record %+v before boot complete, want none", got)
			}
			clk.Advance(time.Hour)
			applied(t, m, hostOff, bootReq(c.target, c.next, c.continuous))
			booted(t, m, clk)
			want := map[statekey.Key]machine.Value{consumed: valid(c.target)}
			if c.next != "" {
				want[consumedNext] = valid(c.next)
			}
			if got := read(m.View(), consumed, consumedNext); !maps.Equal(got, want) {
				t.Errorf("recorded %+v, want %+v", got, want)
			}
		})
	}
	t.Run("a boot with no request records nothing new", func(t *testing.T) {
		m, clk := driven(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
		mustDo(t, m, bootReq("UefiBootNext", "Boot0002", false), machine.Applied)
		booted(t, m, clk)
		booted(t, m, clk)
		want := map[statekey.Key]machine.Value{consumed: valid("UefiBootNext"), consumedNext: valid("Boot0002")}
		if got := read(m.View(), consumed, consumedNext); !maps.Equal(got, want) {
			t.Errorf("after a second boot %+v, want the first boot's record %+v", got, want)
		}
	})
}

// A Disabled request holds its target and mode, and no boot takes it or records it.
func TestDisabledRequest(t *testing.T) {
	m, clk := driven(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
	mustDo(t, m, cmd(bmc, machine.Boot{Computer: "host", Target: "Cd", Mode: "Legacy", Disabled: true}), machine.Applied)
	booted(t, m, clk)
	want := map[statekey.Key]machine.Value{bootTarget: valid("Cd"), bootMode: valid("Legacy"),
		bootEnabled: valid(statekey.Disabled)}
	if got := read(m.View(), bootTarget, bootMode, bootEnabled, consumed); !maps.Equal(got, want) {
		t.Errorf("after a boot %+v, want the request held and nothing consumed %+v", got, want)
	}
	restoresInto(t, m, rigOpts{state: standby(), hosts: none(machine.OSHonours)}, "a Disabled request does not restore")
}

// A hung POST holds its state: boot never completes and a one-time request is not consumed, yet settings staged for
// the POST apply as it enters its first state.
func TestPostHang(t *testing.T) {
	t.Run("POST holds at the state, settings apply, the request stays", func(t *testing.T) {
		m, clk := driven(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
		applied(t, m, hang(memInit), bootReq("Pxe", "", false), stageQuiet, hostOn)
		if got := read(m.View(), quietApplied, quietStaged); !maps.Equal(got,
			map[statekey.Key]machine.Value{quietApplied: valid("Disabled")}) {
			t.Errorf("at the first POST state the settings read %+v, want applied", got)
		}
		clk.Advance(time.Hour)
		got := read(m.View(), hostBoot, bootTarget, consumed)
		want := map[statekey.Key]machine.Value{hostBoot: valid(memInit), bootTarget: valid("Pxe")}
		if !maps.Equal(got, want) {
			t.Errorf("an hour into a hung POST %+v, want %+v", got, want)
		}
	})
	t.Run("set while POST stands at the state, it stops there; cleared, POST goes on", func(t *testing.T) {
		m, clk := driven(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
		mustDo(t, m, hostOn, machine.Applied)
		clk.Advance(2 * time.Second)
		mustDo(t, m, hang(memInit), machine.Applied)
		clk.Advance(time.Hour)
		if got := read(m.View(), hostBoot); got[hostBoot] != valid(memInit) {
			t.Fatalf("boot progress %+v, want held at %s", got, memInit)
		}
		mustDo(t, m, unhang(), machine.Applied)
		clk.Advance(3*time.Second - time.Nanosecond)
		if got := read(m.View(), hostBoot); got[hostBoot] != valid(memInit) {
			t.Errorf("boot progress %+v before the state's time from the clear, want %s", got, memInit)
		}
		clk.Advance(time.Nanosecond)
		if got := read(m.View(), hostBoot); got[hostBoot] != valid(complete) {
			t.Errorf("boot progress %+v at the state's time from the clear, want boot complete", got)
		}
	})
	t.Run("cleared at a state held for no time, POST goes on with the clearing", func(t *testing.T) {
		clk := &reachedArms{Driven: clock.NewDriven(epoch)}
		m := build(t, rigOpts{clk: clk, state: standby(), hosts: map[string]machine.Host{"host": {OS: machine.OSIgnores,
			Post: []machine.Step{{State: cpuInit}, {State: memInit, For: time.Second}, {State: complete}}, Complete: complete}}})
		applied(t, m, hang(cpuInit), hostOn)
		wantValue(t, m, hostBoot, cpuInit, "hung at the state held for no time")
		applied(t, m, unhang())
		wantValue(t, m, hostBoot, memInit, "as the clearing returns")
		if n := clk.reached.Load(); n != 0 {
			t.Errorf("%d timers armed at an instant already reached, want none", n)
		}
	})
	t.Run("a hang at a state POST has passed holds the next boot", func(t *testing.T) {
		m, clk := driven(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
		mustDo(t, m, hostOn, machine.Applied)
		clk.Advance(2 * time.Second)
		mustDo(t, m, hang(cpuInit), machine.Applied)
		clk.Advance(time.Hour)
		if got := read(m.View(), hostBoot); got[hostBoot] != valid(complete) {
			t.Fatalf("boot progress %+v, want this boot complete", got)
		}
		applied(t, m, hostOff, hostOn)
		clk.Advance(time.Hour)
		if got := read(m.View(), hostBoot); got[hostBoot] != valid(cpuInit) {
			t.Errorf("boot progress %+v on the next boot, want held at %s", got, cpuInit)
		}
	})
	t.Run("a hang at no POST state, at boot complete, on a part or from a controller is refused", func(t *testing.T) {
		m := build(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
		mustDo(t, m, hang(canary), machine.Invalid)
		mustDo(t, m, hang(complete), machine.Invalid)
		mustDo(t, m, hang(""), machine.Invalid)
		mustDo(t, m, cmd(operator, machine.Fault{Target: "gpu1", Name: statekey.FaultPostHang, Arg: memInit}),
			machine.Invalid)
		mustDo(t, m, cmd(bmc, machine.Fault{Target: "host", Name: statekey.FaultPostHang, Arg: memInit}),
			machine.Unreachable)
		if got := read(m.View(), hung); len(got) != 0 {
			t.Errorf("refused hangs left %+v", got)
		}
		noPost := build(t, rigOpts{state: standby()})
		mustDo(t, noPost, hang(memInit), machine.Invalid)
	})
}

// The new mailbox keys and a hang carry over a snapshot, and a snapshot that holds them wrongly is refused.
func TestMailboxSnapshot(t *testing.T) {
	cfg := rigOpts{state: standby(), hosts: none(machine.OSHonours)}
	heldPost := func(t *testing.T) []byte {
		t.Helper()
		clk := clock.NewDriven(epoch)
		o := cfg
		o.clk = clk
		m := build(t, o)
		applied(t, m, order("Boot0002", "Boot0001"), attach("VirtualMedia1", "//share.example/a.iso"),
			bootReq("UefiBootNext", "Boot0001", false))
		booted(t, m, clk)
		applied(t, m, hang(memInit), hostOn)
		clk.Advance(time.Hour)
		return saved(t, m)
	}
	restoreInto := func(t *testing.T, blob []byte, want ...error) *machine.Core {
		t.Helper()
		clk := clock.NewDriven(epoch.Add(2 * time.Hour))
		o := cfg
		o.clk = clk
		m := build(t, o)
		err := m.Restore(bytes.NewReader(blob))
		if len(want) == 0 && err != nil || len(want) > 0 && !errors.Is(err, want[0]) {
			t.Errorf("Restore = %v, want %v", err, want)
		}
		return m
	}
	t.Run("restores whole, and the hang still holds", func(t *testing.T) {
		m := restoreInto(t, heldPost(t))
		want := map[statekey.Key]machine.Value{bootOrder: valid(`["Boot0002","Boot0001"]`),
			slot1: valid("//share.example/a.iso"), consumed: valid("UefiBootNext"), consumedNext: valid("Boot0001"),
			hung: valid(memInit), hostBoot: valid(memInit)}
		if got := read(m.View(), bootOrder, slot1, consumed, consumedNext, hung, hostBoot); !maps.Equal(got, want) {
			t.Errorf("restored %+v, want %+v", got, want)
		}
		mustDo(t, m, unhang(), machine.Applied)
		restoresInto(t, m, cfg, "a save just after the clear does not restore")
	})
	blob := heldPost(t)
	for name, data := range map[string][]byte{
		"a boot order that is no list of entries": withText(t, blob, bootOrder, canary),
		"a boot order with an empty entry":        withText(t, blob, bootOrder, `["Boot0001",""]`),
		"an attachment with no image":             withText(t, blob, slot1, ""),
		"an attachment of no computer": mutate(t, blob, func(v map[string]any) {
			stateOf(v)[statekey.Attached("gpu1", "VirtualMedia1").String()] = map[string]any{"text": "x", "validity": "valid"}
		}),
		"an attachment to a slot with no name": mutate(t, blob, func(v map[string]any) {
			stateOf(v)[statekey.Attached("host", "").String()] = map[string]any{"text": "x", "validity": "valid"}
		}),
		"a hang at no POST state": withText(t, blob, hung, canary),
		"a hang at boot complete": mutate(t, blob, func(v map[string]any) {
			entry(v, hung)["text"] = complete
			entry(v, hostBoot)["text"] = complete
		}),
		"a hung POST with a step still to come": mutate(t, blob, func(v map[string]any) {
			v["scheduled"] = append(v["scheduled"].([]any), map[string]any{"target": "host",
				"due": epoch.Add(3 * time.Hour).Format(time.RFC3339Nano), "event": "boot-progress"})
		}),
		"a POST held at a state with no hang": mutate(t, blob, func(v map[string]any) {
			delete(stateOf(v), hung.String())
		}),
		"a failed apply shown on a host that states none": mutate(t, blob, func(v map[string]any) {
			stateOf(v)[statekey.Region("host", statekey.ApplyFailed).String()] = map[string]any{"text": "A.1",
				"validity": "valid"}
		}),
		"a failed apply armed on a host that states none": mutate(t, blob, func(v map[string]any) {
			stateOf(v)[statekey.Faulted("host", statekey.FaultApplyFails).String()] = map[string]any{"text": "A.1",
				"validity": "valid"}
		}),
		"a host fault holding text": mutate(t, blob, func(v map[string]any) {
			stateOf(v)[statekey.Faulted("host", statekey.FaultUnconsumed).String()] = map[string]any{"text": "x",
				"validity": "valid"}
		}),
		"an emptying on a host whose settings no part holds": mutate(t, blob, func(v map[string]any) {
			stateOf(v)[statekey.Region("host", statekey.SettingsEmptied).String()] = map[string]any{"text": "bios",
				"validity": "valid"}
		}),
	} {
		t.Run(name, func(t *testing.T) { restoreInto(t, data, machine.ErrSnapshot) })
	}
	t.Run("no bootable device held on a host that states no no-boot state", func(t *testing.T) {
		hosts := none(machine.OSHonours)
		h := hosts["host"]
		h.NoBoot = ""
		hosts["host"] = h
		o := rigOpts{state: standby(), hosts: hosts}
		data := mutate(t, saved(t, build(t, o)), func(v map[string]any) {
			stateOf(v)[statekey.Faulted("host", statekey.FaultNoBoot).String()] = map[string]any{"text": "",
				"validity": "valid"}
		})
		if err := build(t, o).Restore(bytes.NewReader(data)); !errors.Is(err, machine.ErrSnapshot) {
			t.Errorf("Restore = %v, want %v", err, machine.ErrSnapshot)
		}
	})
	t.Run("a stated failed apply, armed and shown, restores", func(t *testing.T) {
		clk := clock.NewDriven(epoch)
		o := rigOpts{state: standby(), hosts: failingHost(true), clk: clk}
		m := build(t, o)
		fail := cmd(operator, machine.Fault{Target: "host", Name: statekey.FaultApplyFails, Arg: "A.1"})
		applied(t, m, fail, stageQuiet)
		booted(t, m, clk)
		applied(t, m, fail)
		o.clk = nil
		restoresInto(t, m, o, "a save with a failure shown and another armed")
	})
	t.Run("a quantity named as a mailbox key is no boot order and no hang", func(t *testing.T) {
		restoreInto(t, mutate(t, blob, func(v map[string]any) {
			stateOf(v)["q:x.boot-order"] = map[string]any{"text": "1", "validity": "valid"}
			stateOf(v)["q:f:host.post-hang"] = map[string]any{"text": "1", "validity": "valid"}
		}))
	})
	t.Run("more attachments than a computer holds are refused", func(t *testing.T) {
		data := mutate(t, blob, func(v map[string]any) {
			stateOf(v)[slot2.String()] = map[string]any{"text": "x", "validity": "valid"}
		})
		restoreInto(t, data)
		defer machine.SetMedia(1)()
		restoreInto(t, data, machine.ErrSnapshot)
	})
}

// A boot request that brings an order writes both in one batch, or neither.
func TestBootWithOrder(t *testing.T) {
	m := build(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
	before := len(allBatches(t, m))
	mustDo(t, m, cmd(bmc, machine.Boot{Computer: "host", Target: "Pxe", Mode: "UEFI",
		Order: []string{"Boot0002", "Boot0001"}}), machine.Applied)
	b := allBatches(t, m)
	if len(b) != before+1 {
		t.Fatalf("%d batches, want one more", len(b)-before)
	}
	want := map[statekey.Key]machine.Value{bootTarget: valid("Pxe"), bootOrder: valid(`["Boot0002","Boot0001"]`)}
	if got := read(m.View(), bootTarget, bootOrder); !maps.Equal(got, want) {
		t.Errorf("after the request %+v, want %+v", got, want)
	}
	mustDo(t, m, cmd(bmc, machine.Boot{Computer: "host", Target: "Cd", Order: []string{"Boot0001", ""}}),
		machine.Invalid)
	if got := read(m.View(), bootTarget, bootOrder); !maps.Equal(got, want) {
		t.Errorf("a refused request changed %+v", got)
	}
}

// The boot order and mode staged for the next POST land in the mailbox as it enters its first state.
func TestStagedBootOrder(t *testing.T) {
	m := build(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
	mustDo(t, m, cmd(bmc, machine.Stage{Computer: "host", Settings: map[string]string{
		statekey.BootEntries: `["Boot0003","Boot0001"]`, statekey.BootMode: "Legacy"}}), machine.Applied)
	if got := read(m.View(), bootOrder, bootMode); len(got) != 0 {
		t.Errorf("before the POST the mailbox holds %+v", got)
	}
	mustDo(t, m, hostOn, machine.Applied)
	want := map[statekey.Key]machine.Value{bootOrder: valid(`["Boot0003","Boot0001"]`), bootMode: valid("Legacy")}
	if got := read(m.View(), bootOrder, bootMode, statekey.Setting("host", statekey.BootEntries)); !maps.Equal(got,
		want) {
		t.Errorf("at the first POST state %+v, want %+v", got, want)
	}
	for _, bad := range []map[string]string{{statekey.BootEntries: "Boot0001"}, {statekey.BootEntries: `[""]`},
		{statekey.BootMode: ""}} {
		mustDo(t, m, cmd(bmc, machine.Stage{Computer: "host", Settings: bad}), machine.Invalid)
	}
}

// failingHost is the rig's host with failed applies of two messages stated, which empty the staged settings where empties.
func failingHost(empties bool) map[string]machine.Host {
	hosts := none(machine.OSHonours)
	h := hosts["host"]
	h.Failures, h.FailureEmpties = []string{"A.1", "A.1.Failed"}, empties
	hosts["host"] = h
	return hosts
}

// A failed apply names a message its host states; one that does not, or on no host, is refused, and a clear names none.
func TestApplyFailsArmed(t *testing.T) {
	fails := func(target, arg string) machine.Command {
		return cmd(operator, machine.Fault{Target: target, Name: statekey.FaultApplyFails, Arg: arg})
	}
	clear := func(arg string) machine.Command {
		return cmd(operator, machine.Fault{Target: "host", Name: statekey.FaultApplyFails, Arg: arg, Clear: true})
	}
	m := build(t, rigOpts{state: standby(), hosts: failingHost(true)})
	for _, arg := range []string{"", "A.2", "kept A.1", "a b"} {
		mustDo(t, m, fails("host", arg), machine.Invalid)
	}
	mustDo(t, m, fails("gpu1", "A.1"), machine.Invalid)
	armed := statekey.Faulted("host", statekey.FaultApplyFails)
	if got := read(m.View(), armed); len(got) != 0 {
		t.Errorf("refused failures left %+v", got)
	}
	mustDo(t, m, fails("host", "A.1.Failed"), machine.Applied)
	if got := read(m.View(), armed); got[armed] != valid("A.1.Failed") {
		t.Errorf("an armed failure holds %+v, want its message", got)
	}
	mustDo(t, m, clear("A.1.Failed"), machine.Invalid)
	mustDo(t, m, clear(""), machine.Applied)
	if got := read(m.View(), armed); len(got) != 0 {
		t.Errorf("a cleared failure left %+v", got)
	}
	mustDo(t, build(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)}), fails("host", "A.1"), machine.Invalid)
	t.Run("a POST with nothing staged leaves it armed for the next that has", func(t *testing.T) {
		clk := clock.NewDriven(epoch)
		m := build(t, rigOpts{state: standby(), hosts: failingHost(false), clk: clk})
		failed := statekey.Region("host", statekey.ApplyFailed)
		applied(t, m, fails("host", "A.1"))
		booted(t, m, clk)
		if got := read(m.View(), armed, failed); got[armed] != valid("A.1") || len(got) != 1 {
			t.Errorf("after a POST with nothing staged %+v, want the failure still armed and none recorded", got)
		}
		applied(t, m, stageQuiet)
		booted(t, m, clk)
		if got := read(m.View(), armed, failed, quietStaged, quietApplied); len(got) != 2 ||
			got[failed] != valid("A.1") || got[quietStaged] != valid("Disabled") {
			t.Errorf("after a POST with a setting staged %+v, want it unapplied and kept, the failure recorded", got)
		}
	})
}

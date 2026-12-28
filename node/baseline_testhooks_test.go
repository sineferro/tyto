// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/operator"
)

const (
	baselineAt = "/admin/v1/machine/baseline"
	levelBox   = "/redfish/v1/Chassis/Self"
	uuidOld    = "2b0c7a51-6d3e-4f82-9a17-c45e08d1f36b"
	uuidSetUp  = "5e0c7a51-6d3e-4f82-9a17-c45e08d1f36b"
	uuidLater  = "4d1c7a51-6d3e-4f82-9a17-c45e08d1f36b"
)

// carded are the changes that give the machine of two bundles a card, whose serial number and UUID its chassis shows at both.
func carded() []machines.Change {
	const sets, body = "platforms/levels/controllers/bmc/", "    body: {Name: Chassis, Model: LEVELS-BOARD}\n"
	rows := `  - {at: "` + levelBox + `#/SerialNumber", source: "q:card1.serial"}` + "\n" +
		`  - {at: "` + levelBox + `#/UUID", source: "q:card1.uuid"}` + "\n"
	return []machines.Change{
		machines.Replace("platforms/levels/hardware.yaml", "components:\n", "components:\n  card1: {kind: card}\n"),
		machines.Replace("machines/levels.yaml", body,
			strings.Replace(body, "}", ", SerialNumber: SYN-CRD-0001, UUID: "+uuidOld+"}", 1)),
		machines.Replace(sets+"L1.yaml", "stated:\n", "stated:\n"+rows),
		machines.Replace(sets+"L2.yaml", "stated:\n", "stated:\n"+rows),
	}
}

func TestBaselineOfNode(t *testing.T) {
	served := func(t *testing.T) *replay { return modelServed(t, levelRig(t, "levels", carded()...)) }
	card := func(serial, uuid string) string {
		return fmt.Sprintf(`{"parts":{"card1":{"serial":%q,"uuid":%q}}}`, serial, uuid)
	}
	replace := func(t *testing.T, r *replay, serial string) {
		t.Helper()
		adminWant(t, r.n, 204, "POST", "/admin/v1/machine/replace", `{"component":"card1","serial":"`+serial+`"}`)
	}
	to := func(t *testing.T, r *replay, bundle string) {
		t.Helper()
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"`+bundle+`"}`)
	}
	is := func(t *testing.T, what string, r *replay, serial, uuid string) {
		t.Helper()
		shows(t, what, r, map[string]string{levelBox + "#/SerialNumber": serial, levelBox + "#/UUID": uuid})
	}
	reset := func(t *testing.T, r *replay) {
		t.Helper()
		adminWant(t, r.n, 204, "POST", "/admin/v1/machine/reset-button", `{"computer":"host"}`)
		r.clk.Advance(time.Hour)
	}
	t.Run("what is set up goes along to another bundle, and so does the setup", func(t *testing.T) {
		r := served(t)
		if r.n.modelNow().m.Frozen() {
			t.Fatal("a node whose computer is on from the start has booted it")
		}
		patched(t, r, card("SYN-CRD-0002", uuidSetUp))
		to(t, r, "b2")
		is(t, "moved", r, "SYN-CRD-0002", uuidSetUp)
		patched(t, r, card("SYN-CRD-0003", uuidLater))
		if m := r.n.modelNow().m; m.Frozen() || !m.FirstPart("card1") {
			t.Error("a move took the machine for one that has booted, or its card for another")
		}
		to(t, r, "b1")
		reset(t, r)
		if !r.n.modelNow().m.Frozen() {
			t.Error("a machine is set up after a reset yet")
		}
		patched(t, r, card("SYN-CRD-0004", uuidOld))
		to(t, r, "b2")
		replace(t, r, "SYN-CRD-0009")
		if m := r.n.modelNow().m; !m.Frozen() || m.FirstPart("card1") {
			t.Error("a new card is the first, or a move set the machine up anew")
		}
		replace(t, r, "SYN-CRD-0003")
		is(t, "the first card", r, "SYN-CRD-0003", uuidLater)
		if text, _ := r.n.modelNow().m.BaselineOf(statekey.Quantity("card1.uuid")); text != uuidLater {
			t.Errorf("the card started with %s", text)
		}
	})
	t.Run("a guest that starts with the node boots no computer, and one that resets itself does", func(t *testing.T) {
		fs := hostsFaked(t)
		r := modelServed(t, hostCfg(t))
		m, h, guest := r.n.modelNow().m, fs.opened()[0], machine.Guest{Computer: theComputer, Start: 1}
		h.tell(machine.GuestBoot{Guest: guest, Found: true})
		if m.Frozen() {
			t.Fatal("the guest's start is a boot")
		}
		if h.tell(machine.GuestReset{Guest: guest}); !m.Frozen() {
			t.Error("a guest's own reset is no boot")
		}
	})
	t.Run("a reset to factory is no boot, and a snapshot keeps the setup in another run", func(t *testing.T) {
		r, other := served(t), served(t)
		patched(t, r, card("SYN-CRD-0002", uuidSetUp))
		adminWant(t, r.n, 204, "POST", "/admin/v1/controller/factory-default", `{"controller":"bmc"}`)
		adminWant(t, other.n, 204, "POST", baselineAt, `{}`)
		adminWant(t, other.n, 204, "POST", "/admin/v1/restore", snapshotOf(t, r.n))
		replace(t, other, "SYN-CRD-0009")
		replace(t, other, "SYN-CRD-0002")
		is(t, "in another run", other, "SYN-CRD-0002", uuidSetUp)
		adminWant(t, other.n, 204, "POST", baselineAt, `{}`)
	})
	t.Run("a snapshot of the format before is that of a node that has booted", func(t *testing.T) {
		r, other := served(t), served(t)
		replace(t, r, "SYN-CRD-0009")
		snap := snapshotOf(t, r.n)
		old := strings.Replace(strings.Replace(snap, `{"format":3,`, `{"format":2,`, 1), `,"setup":true`, "", 1)
		if len(old) == len(snap) || !strings.Contains(old, `"machine":{"format":2,`) {
			t.Fatalf("the snapshot is %s", snap)
		}
		adminWant(t, other.n, 204, "POST", "/admin/v1/restore", old)
		if m := other.n.modelNow().m; !m.Frozen() || m.FirstPart("card1") {
			t.Error("the machine has not booted, or its new card is the first")
		}
		shows(t, "restored", other, map[string]string{levelBox + "#/SerialNumber": "SYN-CRD-0009"})
	})
	t.Run("the act ends the setup, once, and changes nothing that is told", func(t *testing.T) {
		r := served(t)
		replace(t, r, "SYN-CRD-0009")
		before, seq := snapshotOf(t, r.n), adminRead[operator.MachineState](t, r.n, "machine").Seq
		told := func() []operator.MachineChange {
			return adminRead[operator.MachineChanges](t, r.n, fmt.Sprintf("machine/changes?after=%d", seq)).Changes
		}
		adminWant(t, r.n, 204, "POST", baselineAt, `{}`)
		if got := told(); len(got) != 0 {
			t.Errorf("a baseline is told as %v", got)
		}
		if before == snapshotOf(t, r.n) {
			t.Error("the snapshot is that of before")
		}
		code, got := adminSend(t, r.n, "POST", baselineAt, `{}`)
		if code != 409 || !strings.Contains(got, `"reason":"baseline-frozen"`) {
			t.Errorf("a second one = %d %s", code, got)
		}
		patched(t, r, card("SYN-CRD-0005", uuidLater))
		adminWant(t, r.n, 200, "POST", "/admin/v1/schedule/add", `{"after":"1s","act":"machine-baseline","body":{"again":true}}`)
		adminWant(t, r.n, 200, "POST", "/admin/v1/clock/advance", `{"by":"1s"}`)
		if got := told(); len(got) != 2 {
			t.Errorf("a card given two numbers, and a baseline, are told as %v", got)
		}
		replace(t, r, "SYN-CRD-0001")
		replace(t, r, "SYN-CRD-0005")
		is(t, "the card of the baseline", r, "SYN-CRD-0005", uuidLater)
	})
}

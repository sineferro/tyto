// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"bytes"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/libhootl/net/rmcp"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/node/blueprint"
)

// A move to a level that starts with a text that no area can hold is refused, as a start there is, and the node goes on at its
// own.
func TestIPMIDeviceMoveRefused(t *testing.T) {
	t.Parallel()
	const card = "  - path: " + countedCard + "\n    style: bmc\n    allow: GET\n    build: PCIeDevice\n    version: v1_14_0\n" +
		"    body: {Name: Card 1, SerialNumber: SYN-CRD-0001, PartNumber: CRD-300, Status: {State: Enabled, Health: OK}}\n"
	at := func(on, serial string) string {
		return strings.NewReplacer("    style:", "    when: "+on+"\n    style:", "SYN-CRD-0001", serial).Replace(card)
	}
	r := modelServed(t, levelRig(t, "counted", append(countedApart(),
		machines.Replace(countedFile, card, at(`["!l2"]`, "SYN-CRD-0001")+at("[l2]", "SYN-"+strings.Repeat("7", 60))))...))
	var bad *blueprint.DeviceError
	err := r.n.level("b2")
	want := "controllers/bmc/L2.yaml: /ipmi/fru/1/board/serialNumber: " + platform.ErrUnfit.Error()
	if !errors.As(err, &bad) || bad.Error() != want {
		t.Errorf("the move: %v, want %q", err, want)
	}
	adminWant(t, r.n, 400, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
	l := lanOf(t, r)
	if got := l.Areas(l.In(replayAccount), 1).Board.SerialNumber; got != "SYN-CRD-0001" {
		t.Errorf("after the refusal the serial number is %q", got)
	}
}

// A move to a level whose parameters its capture cannot serve is refused, naming the file of that level, and the node goes on
// at the one that it is at.
func TestIPMILANMoveRefused(t *testing.T) {
	t.Parallel()
	const l2 = "platforms/counted/controllers/bmc/L2.yaml"
	r := modelServed(t, levelRig(t, "counted", append(countedApart(), machines.Replace(l2,
		"backupGateway: {value: 192.0.2.254}", `mac: {at: "`+theOnlyLAN+`#/Name"}`))...))
	l := lanOf(t, r)
	s := l.As(replayAccount, rmcp.PrivilegeOperator)
	var bad *blueprint.ParameterError
	err := r.n.level("b2")
	if want := "controllers/bmc/L2.yaml: /ipmi/lan/mac: " + controller.ErrLANValue.Error(); !errors.As(err, &bad) ||
		bad.Error() != want {
		t.Errorf("the move: %v, want %q", err, want)
	}
	adminWant(t, r.n, 400, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
	l.WantLAN("after the refusal", s, map[uint8][]byte{14: {192, 0, 2, 254}})
}

// Each level judges the commands of its image's profile by the state that a node starts there with, however it came there.
func TestIPMIOEMLevels(t *testing.T) {
	t.Parallel()
	const l1, l2 = "IMG-ALPHA-STD-L1.bin", "IMG-ALPHA-STD-L2.bin"
	shows := func(t *testing.T, r *replay, what string, want byte) {
		t.Helper()
		got := r.n.current().IPMITable(t.Context(), func() error { return nil }).OEMAnswer(0)
		if !bytes.Equal(got, []byte{want}) {
			t.Errorf("%s the command answers % x, want %d", what, got, want)
		}
	}
	t.Run("each of its own image", func(t *testing.T) {
		t.Parallel()
		r := modelServed(t, levelRig(t, "levels", imaged("L1", l1, 7), imaged("L2", l2, 8)))
		shows(t, r, "at the start", 7)
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		shows(t, r, "after a move", 8)
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b1"}`)
		shows(t, r, "after the move back", 7)
		operated(t, r.n, "firmware", `{"component":"bmc","firmware":"image","slot":"active","version":"`+l2+`"}`)
		shows(t, r, "after an update", 8)
	})
	t.Run("of another's image", func(t *testing.T) {
		t.Parallel()
		changes := []machines.Change{imaged("L1", l1, 7), imaged("L2", l1, 8)}
		r := modelServed(t, levelRig(t, "levels", changes...))
		at2 := modelledCfg(t, craftedNamed(t, "levels", changes...), "b2")
		_, started := at2.New(t, clock.NewDriven(epoch))
		want := "families/levels.yaml: /ipmi/oem/value/0/answer/0/source: " + controller.ErrOEMValue.Error()
		for by, err := range map[string]error{"a move": r.n.level("b2"), "a check": at2.Check(t), "a start": started} {
			var bad *blueprint.CommandError
			if !errors.As(err, &bad) || bad.Error() != want {
				t.Errorf("%s: %v, want %q", by, err, want)
			}
		}
		shows(t, r, "after the refusal", 7)
	})
}

// imaged gives the levels machine IPMI at the level named, and the profile of its image a command that answers n for image.
func imaged(level, image string, n int) machines.Change {
	set := machines.Replace("platforms/levels/controllers/bmc/"+level+".yaml", "stated:\n", "ipmi: {}\nstated:\n")
	to := "    channel: STD\n    version: " + level + "\n    profile:\n"
	row := machines.Replace("families/levels.yaml", "  - line: ALPHA\n"+to, "  - line: ALPHA\n"+to+
		"      ipmi: {oem: {from: manual, value: [{netFn: 0x34, command: 1, level: user, "+
		"answer: [{source: bmc.image.active, words: {"+image+": "+strconv.Itoa(n)+"}}]}]}}\n")
	return func(dir string) error { return errors.Join(set(dir), row(dir)) }
}

// A move to a level whose capture cannot have the commands is refused, and the node goes on at its own.
func TestIPMIOEMMoveRefused(t *testing.T) {
	t.Parallel()
	const dated = `v2-00, DateTime: "2026-01-01T02:00:00+02:00",` + "\n      ServiceIdentification: "
	r := modelServed(t, levelRig(t, "counted", append(countedApart(),
		machines.Replace(countedFile, dated+"rack 7 unit 3", dated+"null"))...))
	l := lanOf(t, r)
	s := l.In(replayAccount)
	var bad *blueprint.CommandError
	err := r.n.level("b2")
	want := "families/counted.yaml: /ipmi/oem/value/3/answer/0/source: " + controller.ErrOEMPlace.Error()
	if !errors.As(err, &bad) || bad.Error() != want {
		t.Errorf("the move: %v, want %q", err, want)
	}
	adminWant(t, r.n, 400, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
	l.WantRack("after the refusal", s, "rack 7 unit 3")
}

// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/roost/wire"
)

const (
	subsystem = "/redfish/v1/Chassis/1/PowerSubsystem"
	supplyA   = subsystem + "/PowerSupplies/A"
	supplyB   = subsystem + "/PowerSupplies/B"
	inputA    = `{"feed":"feed-a"}`
	inputB    = `{"feed":"feed-b"}`
)

// twoFeeds is the surface machine with a supply on each of two feeds, which its BMC shows: the input of each supply and whether
// both have one, and a sensor of each supply over IPMI.
func twoFeeds() []machines.Change {
	const (
		root  = "      Systems: {\"@odata.id\": /redfish/v1/Systems}\n"
		chart = "{regions: [power], parentEvents: {ac-loss: propagate, ac-restore: power-on}}\n"
	)
	resources := collection("ChassisCollection", "/redfish/v1/Chassis", "/redfish/v1/Chassis/1") +
		resource("Chassis", "v1_29_0", "/redfish/v1/Chassis/1", `Name: Chassis, PowerSubsystem: {"@odata.id": `+subsystem+`}`) +
		resource("PowerSubsystem", "v1_2_0", subsystem, `Name: Power, `+
			`PowerSupplies: {"@odata.id": `+subsystem+`/PowerSupplies}, `+
			`PowerSupplyRedundancy: [{RedundancyType: NPlusM, Status: {State: Enabled, Health: OK}}]`) +
		collection("PowerSupplyCollection", subsystem+"/PowerSupplies", supplyA, supplyB)
	rows, records := "", "ipmi:\n  sdr:\n"
	for i, at := range []string{supplyA, supplyB} {
		resources += resource("PowerSupply", "v1_8_0", at, "Name: Supply, LineInputStatus: Normal")
		rows += fmt.Sprintf("  - {at: %q, source: psu%d.power, words: {\"on\": Normal, \"off\": LossOfInput}}\n",
			at+"#/LineInputStatus", i+1)
		records += fmt.Sprintf("    - id: %d\n"+
			"      compact: {owner: 0x20, number: %[1]d, type: 8, eventType: 0x6f, readingMask: 9}\n"+
			"      reading: {source: psu%[1]d.power, states: {\"on\": 1, \"off\": 9}}\n", i+1)
	}
	rows += fmt.Sprintf("  - {at: %q, source: psu1.power, words: {\"on\": OK, \"off\": Warning}, "+
		"while: \"mirror(psu2.power) == on\", else: Warning}\n", subsystem+"#/PowerSupplyRedundancy/0/Status/Health")
	return []machines.Change{
		machines.Replace("machines/surface.yaml", root, root+"      Chassis: {\"@odata.id\": /redfish/v1/Chassis}\n"),
		machines.Replace("machines/surface.yaml", "resources:\n", "resources:\n"+resources),
		machines.Replace(surfaceSet, "ipmi: {}\n", records),
		machines.Replace(surfaceSet, "stated:\n", "stated:\n"+rows),
		machines.Replace(surfaceHardware, "power:\n  sources: {feed-a: {external: true}}\n  graph: {feed-a: []}\n",
			"components:\n  psu1: {kind: psu}\n  psu2: {kind: psu}\n"+
				"power:\n  sources: {feed-a: {external: true}, feed-b: {external: true}}\n"+
				"  graph: {feed-a: [psu1], feed-b: [psu2]}\n"),
		machines.Replace(surfaceHardware, "statechart:\n", "statechart:\n  psu1: "+chart+"  psu2: "+chart),
	}
}

// resource is a resource of a machine file, with the members of body.
func resource(build, version, path, body string) string {
	return "  - path: " + path + "\n    style: bmc\n    allow: GET\n    build: " + build + "\n    version: " + version +
		"\n    body: {" + body + "}\n"
}

func collection(kind, path string, members ...string) string {
	return "  - path: " + path + "\n    style: bmc\n    allow: GET\n    collection: {type: " + kind +
		", name: Members, members: [" +
		strings.Join(members, ", ") + "]}\n"
}

// wantSupplies checks what the BMC shows of the inputs of supplies A and B, of their redundancy and of the computer, in the
// session of token.
func wantSupplies(t *testing.T, r *replay, token, after string, want ...string) {
	t.Helper()
	var got []string
	for _, at := range []string{supplyA, supplyB, subsystem, theSystem} {
		a := r.Send(t, &wire.Request{Method: "GET", Target: at, Proto: "HTTP/1.1",
			Headers: []wire.Header{{Name: "Host", Value: "bmc"}, {Name: "X-Auth-Token", Value: token}}})
		if a.Status != 200 {
			t.Fatalf("after %s, %s = %d, want the session to read it", after, at, a.Status)
		}
		var shows struct {
			LineInputStatus, PowerState string
			PowerSupplyRedundancy       []struct{ Status struct{ Health string } }
		}
		testkit.Must(t, json.Unmarshal(a.Body, &shows))
		text := shows.LineInputStatus + shows.PowerState
		for _, set := range shows.PowerSupplyRedundancy {
			text += set.Status.Health
		}
		got = append(got, text)
	}
	if !slices.Equal(got, want) {
		t.Errorf("after %s the supplies' inputs, their redundancy and the computer show %q, want %q", after, got, want)
	}
}

func TestTwoFeeds(t *testing.T) {
	t.Parallel()
	t.Run("one of two feeds lost, then the other, and each back", func(t *testing.T) {
		t.Parallel()
		r := modelServed(t, levelRig(t, "surface", twoFeeds()...))
		boot := r.bootTime(t)
		l := lanOf(t, r)
		s := l.In(replayAccount)
		sensors := func(after string, want ...byte) {
			t.Helper()
			if got := []byte{l.reading(s, 1)[2], l.reading(s, 2)[2]}; !bytes.Equal(got, want) {
				t.Errorf("after %s the supplies' sensors have the states % x, want % x", after, got, want)
			}
		}
		token := tokenOf(t, r)
		wantSupplies(t, r, token, "the start", "Normal", "Normal", "OK", "On")
		sensors("the start", 1, 1)
		operated(t, r.n, "ac-loss", inputB)
		wantSupplies(t, r, token, "the loss of B", "Normal", "LossOfInput", "Warning", "On")
		sensors("the loss of B", 1, 9)
		operated(t, r.n, "ac-restore", inputB)
		wantSupplies(t, r, token, "the return of B", "Normal", "Normal", "OK", "On")
		operated(t, r.n, "ac-loss", inputA)
		wantSupplies(t, r, token, "the loss of A", "LossOfInput", "Normal", "Warning", "On")
		operated(t, r.n, "ac-loss", inputB)
		r.wantDropped(t, "GET", theSystem)
		operated(t, r.n, "ac-restore", inputB)
		r.wantDropped(t, "GET", theSystem)
		r.clk.Advance(boot)
		if got := readWith(t, r, theSystem, token); got != 401 {
			t.Errorf("the session from before both feeds were lost = %d once booted, want 401", got)
		}
		token = tokenOf(t, r)
		wantSupplies(t, r, token, "the return of B alone", "LossOfInput", "Normal", "Warning", "Off")
		operated(t, r.n, "ac-restore", inputA)
		wantSupplies(t, r, token, "the return of A", "Normal", "Normal", "OK", "Off")
	})
	t.Run("an AC cycle with a feed lost boots the BMC and gives the feed back to no supply", func(t *testing.T) {
		t.Parallel()
		r := modelServed(t, levelRig(t, "surface", twoFeeds()...))
		boot := r.bootTime(t)
		operated(t, r.n, "ac-loss", inputB)
		operated(t, r.n, "ac-cycle", `{"computer":"host"}`)
		r.wantDropped(t, "GET", theSystem)
		r.clk.Advance(boot)
		wantSupplies(t, r, tokenOf(t, r), "the cycle", "Normal", "LossOfInput", "Warning", "On")
	})
	t.Run("a snapshot with a feed lost restores it lost", func(t *testing.T) {
		t.Parallel()
		r := modelServed(t, levelRig(t, "surface", twoFeeds()...))
		operated(t, r.n, "ac-loss", inputB)
		snap := snapshotOf(t, r.n)
		operated(t, r.n, "ac-restore", inputB)
		adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
		wantSupplies(t, r, tokenOf(t, r), "the restore", "Normal", "LossOfInput", "Warning", "On")
		operated(t, r.n, "ac-loss", inputA)
		r.wantDropped(t, "GET", theSystem)
	})
	t.Run("boot flags that a loss of the BMC's power ends outlive the loss of one feed", func(t *testing.T) {
		t.Parallel()
		r := modelServed(t, levelRig(t, "boot", append(bootingWith("{}", expiring),
			machines.Replace(bootHardware, "sources: {feed-a: {external: true}}",
				"sources: {feed-a: {external: true}, feed-b: {external: true}}"))...))
		l := lanOf(t, r)
		s := l.Operates()
		l.setsFlags("PXE once", s, onceUEFI, toPXE)
		l.chassis("clear none", s, 0, setBootOptions, bootClearing, 8)
		operated(t, r.n, "ac-loss", inputB)
		wantOverride(t, r, "after the loss of B", "Once Pxe UEFI")
		operated(t, r.n, "ac-loss", inputA)
		operated(t, r.n, "ac-restore", inputA)
		bmcBooted(t, r)
		wantOverride(t, r, "after the loss of both", "Disabled Pxe UEFI")
	})
}

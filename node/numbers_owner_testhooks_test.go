// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/nodeapi"
	"github.com/sineferro/tyto/nodeapi/bodies"
)

const (
	integrityFile = "machines/integrity.yaml"
	integritySet  = "platforms/integrity/controllers/bmc/L1.yaml"
	integrityBox  = "/redfish/v1/Chassis/1"
	nicPort       = "/redfish/v1/Systems/1/EthernetInterfaces/P1"
)

// boxed are the changes that give the integrity machine's chassis these members, and rows for them.
func boxed(members string, rows ...string) []machines.Change {
	out := []machines.Change{machines.Replace(integrityFile, "      Name: Chassis\n", "      Name: Chassis\n"+members)}
	for _, row := range rows {
		out = append(out, machines.Replace(integritySet, "stated:\n", "stated:\n"+row))
	}
	return out
}

func boxRow(member, source string) string {
	return fmt.Sprintf("  - {at: \"%s#/%s\", source: \"q:%s\"}\n", integrityBox, member, source)
}

// secondPort has the chassis show the address of a second port of the card.
func secondPort() []machines.Change {
	return boxed("      MACAddress: \"02:00:5E:00:20:03\"\n", boxRow("MACAddress", "nic1.mac.P2"))
}

// noEvent requires the machine to have had no change but by what do does.
func noEvent(t *testing.T, what string, r *replay, do func()) {
	t.Helper()
	before := adminRead[bodies.MachineState](t, r.n, "machine").Seq
	do()
	if after := adminRead[bodies.MachineState](t, r.n, "machine").Seq; after != before {
		t.Errorf("%s: the machine went from %d to %d", what, before, after)
	}
}

func sentBack(t *testing.T, r *replay) {
	t.Helper()
	body, err := json.Marshal(adminRead[nodeapi.Numbers](t, r.n, "machine/identity"))
	testkit.Must(t, err)
	patched(t, r, string(body))
}

// A place whose member tells what its number is of has no copy of another kind of number, whatever the texts are.
func TestIdentityOfOneText(t *testing.T) {
	t.Parallel()
	t.Run("a serial number that is a UUID", func(t *testing.T) {
		r := modelServed(t, levelRig(t, "integrity", append(boxed("      UUID: "+unitUUID+"\n      Model: "+unitUUID+"\n"),
			machines.Replace(integrityFile, "SerialNumber: SYN-NIC-0001", "SerialNumber: "+unitUUID))...))
		patched(t, r, `{"parts":{"nic1":{"serial":"SN-2"}}}`)
		shows(t, "the card's", r, map[string]string{adapterAt + "#/SerialNumber": "SN-2", integrityBox + "#/UUID": unitUUID,
			integrityBox + "#/Model": "SN-2"})
		patched(t, r, `{"parts":{"accel1":{"serial":"SN-3"}}}`)
		patched(t, r, ofResource(integrityBox, "uuid", "5e0c7a51-6d3e-4f82-9a17-c45e08d1f36b"))
		shows(t, "the chassis'", r, map[string]string{adapterAt + "#/SerialNumber": "SN-2",
			integrityBox + "#/UUID": "5e0c7a51-6d3e-4f82-9a17-c45e08d1f36b"})
	})
	t.Run("a serial number that is the digits of a MAC address", func(t *testing.T) {
		at := nodetest.TheOnlyLAN
		r := modelServed(t, levelRig(t, "counted", machines.Replace(countedFile, "SYN-CRD-0001", `"02005E00AB08"`),
			machines.Replace(countedFile, `MACAddress: "02:00:5E:00:00:08"`, `MACAddress: "02005E00AB08"`)))
		patched(t, r, `{"parts":{"card1":{"serial":"SN-NEW-2"}}}`)
		shows(t, "the card's", r, map[string]string{cardAt + "#/SerialNumber": "SN-NEW-2", at + "#/MACAddress": "02005E00AB08"})
		if got := adminRead[nodeapi.Numbers](t, r.n, "machine/identity").Resources[at]["mac"]; got != "02005E00AB08" {
			t.Errorf("the interface's address is told as %q", got)
		}
		patched(t, r, ofResource(at, "mac", "02:00:5E:00:40:01"))
		shows(t, "the interface's", r, map[string]string{cardAt + "#/SerialNumber": "SN-NEW-2",
			at + "#/MACAddress": "02005E004001"})
	})
	t.Run("an address that no card has, shown twice, keeps no other number from a change", func(t *testing.T) {
		const mac = "03:00:5E:00:20:01"
		r := modelServed(t, levelRig(t, "integrity",
			machines.Replace(integrityFile, `body: {Name: Interface, MACAddress: "02:00:5E:00:20:01",`,
				`body: {Name: Interface, MACAddress: "`+mac+`", PermanentMACAddress: "`+mac+`",`),
			machines.Replace(integrityFile, `Ethernet: {PermanentMACAddress: "02:00:5E:00:20:01"}`,
				`Ethernet: {PermanentMACAddress: "`+mac+`"}`)))
		patched(t, r, `{"parts":{"accel1":{"serial":"SN-2"}}}`)
		noEvent(t, "what it tells, sent back", r, func() { sentBack(t, r) })
		patched(t, r, `{"parts":{"nic1":{"mac.P1":"02:00:5E:00:30:01"}}}`)
		shows(t, "the card's", r, map[string]string{nicPort + "#/PermanentMACAddress": "02:00:5E:00:30:01"})
	})
	t.Run("a serial number that is a word or zeros is its place's alone", func(t *testing.T) {
		for _, word := range []string{"Default string", "Synthetic", "System", "0000000000", "SN1"} {
			r := modelServed(t, levelRig(t, "counted",
				machines.Replace(countedFile, "      Name: System\n", "      Name: System\n      SerialNumber: \""+word+
					"\"\n      SKU: \""+word+"\"\n"),
				machines.Replace(countedFile, "body: {Name: Manager, ManagerType: BMC,",
					"body: {Name: Manager, ManagerType: BMC, SerialNumber: \""+word+"\",")))
			patched(t, r, ofResource(countedOne, "serial", "SYN-SYS-0002"))
			shows(t, word, r, map[string]string{countedOne + "#/SerialNumber": "SYN-SYS-0002", countedOne + "#/SKU": word,
				countedBMC + "#/SerialNumber": word})
		}
	})
	t.Run("a GUID at a place with no row for it", func(t *testing.T) {
		r := modelServed(t, levelRig(t, "integrity", machines.Replace(integritySet,
			`  - {at: "`+functionsAt+`/2#/InfiniBand/PermanentNodeGUID",`+"\n"+`    source: "q:nic1.guid"}`+"\n", "")))
		patched(t, r, `{"parts":{"nic1":{"mac.P1":"02:00:5E:00:30:01"}}}`)
		shows(t, "the card's", r, map[string]string{functionsAt + "/1#/InfiniBand/PermanentNodeGUID": "02005e0300003000",
			functionsAt + "/2#/InfiniBand/PermanentNodeGUID": "02005e0300003000"})
	})
	t.Run("a UUID that two parts have alike, by the path of one", func(t *testing.T) {
		const uuid, next = "2b0c7a51-6d3e-4f82-9a17-c45e08d1f36b", "5e0c7a51-6d3e-4f82-9a17-c45e08d1f36b"
		row := `  - {at: "` + adapterAt + `#/UUID", source: "q:nic1.uuid"}` + "\n"
		r := modelServed(t, levelRig(t, "integrity", append(boxed("      UUID: "+uuid+"\n", row),
			machines.Replace(integrityFile, "body: {Name: Network Card,", "body: {Name: Network Card, UUID: "+uuid+","))...))
		patched(t, r, ofResource(adapterAt, "uuid", next))
		shows(t, "the card's", r, map[string]string{adapterAt + "#/UUID": next, accelAt + "#/UUID": uuid,
			integrityBox + "#/UUID": uuid})
	})
}

// A number that is given as it is stays, by whichever name, and leads and contradicts no other.
func TestIdentityGivenAsItIs(t *testing.T) {
	t.Parallel()
	const old, next = "02:00:5E:00:20:01", "02:00:5E:00:30:03"
	want := map[string]string{nicPort + "#/MACAddress": old, integrityBox + "#/MACAddress": next,
		functionsAt + "/1#/InfiniBand/PermanentPortGUID": "02005e0300002001",
		functionsAt + "/1#/InfiniBand/PermanentNodeGUID": "02005e0300003000"}
	port, box := fmt.Sprintf(`%q:{"mac":%q}`, nicPort, old), fmt.Sprintf(`%q:{"mac":%q}`, integrityBox, next)
	for name, body := range map[string]string{
		"by the part": `{"parts":{"nic1":{"mac.P1":"` + old + `","mac.P2":"` + next + `"}}}`,
		"by path":     `{"resources":{` + port + `,` + box + `}}`,
		"by the part, and by path": `{"parts":{"nic1":{"mac.P1":"` + old + `","mac.P2":"02:00:5E:00:20:03"}},` +
			`"resources":{` + box + `}}`,
		"by path, and by the part": `{"parts":{"nic1":{"mac.P2":"` + next + `"}},"resources":{` + port + `,` +
			strings.Replace(box, next, "02:00:5E:00:20:03", 1) + `}}`,
	} {
		t.Run(name, func(t *testing.T) {
			r := modelServed(t, levelRig(t, "integrity", secondPort()...))
			patched(t, r, body)
			shows(t, name, r, want)
		})
	}
	t.Run("an address that another card was given", func(t *testing.T) {
		r := modelServed(t, levelRig(t, "integrity", boxed("      MACAddress: \"02:00:5E:00:90:01\"\n",
			boxRow("MACAddress", "accel1.mac.P1"))...))
		patched(t, r, `{"parts":{"accel1":{"mac.P1":"02:00:5E:00:20:02"}}}`) // which the second port's GUID is made from
		patched(t, r, `{"parts":{"nic1":{"mac.P1":"`+old+`","serial":"SN-2"}}}`)
		shows(t, "the card's", r, map[string]string{functionsAt + "/2#/InfiniBand/PermanentPortGUID": "02005e0300002002"})
	})
	t.Run("a placeholder that blanks pad", func(t *testing.T) {
		r := modelServed(t, levelRig(t, "integrity", machines.Replace(integrityFile,
			"UUID: 2b0c7a51-6d3e-4f82-9a17-c45e08d1f36b", `UUID: "N/A "`)))
		noEvent(t, "what it tells, sent back", r, func() { sentBack(t, r) })
		patched(t, r, `{"parts":{"accel1":{"uuid":"N/A","serial":"SN-2"}}}`)
		shows(t, "the accelerator's", r, map[string]string{accelAt + "#/UUID": "N/A "})
	})
	t.Run("a number that is empty is not told", func(t *testing.T) {
		r := modelServed(t, levelRig(t, "integrity", boxed("      SerialNumber: \"\"\n      PartNumber: BOX-1\n")...))
		got := adminRead[nodeapi.Numbers](t, r.n, "machine/identity").Resources[integrityBox]
		if _, told := got["serial"]; told || got["part-number"] != "BOX-1" {
			t.Errorf("the chassis' numbers are %v", got)
		}
	})
}

// What a client wrote over a number shows until that number changes, also where it changes as it follows another.
func TestIdentityUnderSettingKept(t *testing.T) {
	t.Parallel()
	writes := func(t *testing.T, r *replay, path, member, text string) {
		t.Helper()
		if got := r.Fetch(t, "PATCH", path, fmt.Sprintf(`{%q:%q}`, member, text)); got.Status/100 != 2 {
			t.Fatalf("a client's PATCH = %d", got.Status)
		}
		shows(t, "set by a client", r, map[string]string{path + "#/" + member: text})
	}
	t.Run("by what is told, sent back, and by another number", func(t *testing.T) {
		r := modelServed(t, levelRig(t, "counted", modelled()...))
		writes(t, r, countedBMC, "Model", "a client's")
		noEvent(t, "sent back", r, func() { sentBack(t, r) })
		patched(t, r, `{"parts":{"card1":{"serial":"SYN-CRD-0001"},"chassis":{"serial":"SYN-CHS-0002"}}}`)
		shows(t, "the card's as it is", r, map[string]string{countedBMC + "#/Model": "a client's"})
	})
	t.Run("not once an address that follows has moved", func(t *testing.T) {
		r := modelServed(t, levelRig(t, "integrity", append(secondPort(),
			machines.Replace(integrityFile, `body: {Name: Interface, MACAddress: "02:00:5E:00:20:01",`,
				`body: {Name: Interface, MACAddress: "02:00:5E:00:20:01", PermanentMACAddress: "02:00:5E:00:20:03",`),
			machines.Replace(integritySet, "  reset-keeps-sessions: {}\n",
				"  reset-keeps-sessions: {}\n  stored-settings: {pointers: [{pointer: /PermanentMACAddress, kind: string}]}\n"),
			machines.Replace(integrityFile, "  - path: "+nicPort+"\n    style: bmc\n    allow: GET\n",
				"  - path: "+nicPort+"\n    style: bmc\n    allow: GET, PATCH\n"))...))
		writes(t, r, nicPort, "PermanentMACAddress", "02:00:5E:00:70:03")
		patched(t, r, `{"parts":{"nic1":{"mac.P1":"02:00:5E:00:30:01"}}}`)
		shows(t, "P1 given", r, map[string]string{nicPort + "#/PermanentMACAddress": "02:00:5E:00:30:03",
			integrityBox + "#/MACAddress": "02:00:5E:00:30:03"})
	})
}

// A place without a row shows the number that the part has from the first change of one of its numbers on, whichever part is in
// then, and the captured one before.
func TestIdentityOfCopyAfterReplacement(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted", boarded()...))
	card, model := cardAt+"#/SerialNumber", countedBMC+"#/Model"
	replace := func(serial string) {
		t.Helper()
		adminWant(t, r.n, 204, "POST", "/admin/v1/machine/replace", `{"component":"card1","serial":"`+serial+`"}`)
	}
	replace("SYN-CRD-0009")
	patched(t, r, `{"parts":{"chassis":{"serial":"SYN-CHS-0002"}}}`)
	shows(t, "a card never renumbered", r, map[string]string{card: "SYN-CRD-0009", model: "SYN-CRD-0001"})
	patched(t, r, `{"parts":{"card1":{"serial":"SYN-CRD-0002"}}}`)
	shows(t, "renumbered", r, map[string]string{card: "SYN-CRD-0002", model: "SYN-CRD-0002"})
	for _, serial := range []string{"SYN-CRD-0003", "SYN-CRD-0001"} {
		replace(serial)
		shows(t, "replaced by "+serial, r, map[string]string{card: serial, model: serial})
	}
	replace("SYN-CRD-0003")
	other := modelServed(t, levelRig(t, "counted", boarded()...))
	adminWant(t, other.n, 204, "POST", "/admin/v1/restore", snapshotOf(t, r.n))
	shows(t, "in another run", other, map[string]string{card: "SYN-CRD-0003", model: "SYN-CRD-0003"})
}

// A number that several places show at one bundle and some of them, or others too, at another is one number at both.
func TestIdentityOfPlacesAcrossLevels(t *testing.T) {
	t.Parallel()
	const file, box, sys = "machines/levels.yaml", "/redfish/v1/Chassis/Self", "/redfish/v1/Systems/Self"
	const next, last = "5e0c7a51-6d3e-4f82-9a17-c45e08d1f36b", "4d1c7a51-6d3e-4f82-9a17-c45e08d1f36b"
	const plain = "    body: {Name: Chassis, Model: LEVELS-BOARD}\n"
	const again = "  - path: " + box + "\n    when: [l2]\n    style: bmc\n    allow: GET\n" +
		"    build: Chassis\n    version: v1_29_0\n"
	uuid := strings.Replace(plain, "}", ", UUID: "+unitUUID+"}", 1)
	for _, c := range []struct{ name, first, second string }{{"the first place is at b1 alone", uuid, plain},
		{"it is at b2 alone", plain, uuid}} {
		t.Run(c.name, func(t *testing.T) {
			r := modelServed(t, levelRig(t, "levels",
				machines.Replace(file, plain, "    when: [\"!l2\"]\n"+c.first+again+c.second),
				machines.Replace(file, "      Model: LEVELS-SYSTEM\n", "      Model: LEVELS-SYSTEM\n      UUID: "+unitUUID+"\n")))
			at := func(bundle, text string) {
				t.Helper()
				want := map[string]string{sys + "#/UUID": text}
				if (bundle == "b1") == (c.first == uuid) {
					want[box+"#/UUID"] = text
				}
				shows(t, bundle, r, want)
				if got := adminRead[nodeapi.Numbers](t, r.n, "machine/identity").Resources[sys]["uuid"]; got != text {
					t.Errorf("%s: %s is told", bundle, got)
				}
			}
			to := func(bundle string) {
				t.Helper()
				adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"`+bundle+`"}`)
			}
			patched(t, r, ofResource(sys, "uuid", next))
			at("b1", next)
			to("b2")
			at("b2", next)
			patched(t, r, ofResource(sys, "uuid", last))
			at("b2", last)
			to("b1")
			at("b1", last)
		})
	}
}

// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller/ipmitable"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
)

const (
	identityAt = "/admin/v1/machine/identity"
	boardNICs  = "/redfish/v1/Systems/1/EthernetInterfaces"
	unitUUID   = "6f1c9d2e-3a4b-4c5d-8e7f-0a1b2c3d4e5f"
	cardAt     = "/redfish/v1/Chassis/1/PCIeDevices/Card1"
	countedBox = "/redfish/v1/Chassis/1"
	countedOne = "/redfish/v1/Systems/1"
	countedBMC = "/redfish/v1/Managers/1"
)

// boarded are the changes that give the counted machine two network interfaces on its board, a serial number, and a UUID that
// its manager and its service root have too, and show the BMC's address and the card's serial number once more each.
func boarded() []machines.Change {
	nic := func(id, body string) string {
		return "  - path: " + boardNICs + "/" + id + "\n    style: bmc\n    allow: GET\n    build: EthernetInterface\n" +
			"    version: v1_12_4\n    body: {Name: Interface, Id: \"" + id + "\", " + body + "}\n"
	}
	return []machines.Change{
		machines.Replace(countedFile, "      Name: Root Service\n", "      Name: Root Service\n      UUID: "+unitUUID+"\n"),
		machines.Replace(countedFile, "      Name: System\n", "      Name: System\n      SerialNumber: SYN-SYS-0001\n"+
			"      UUID: "+unitUUID+"\n      EthernetInterfaces: {\"@odata.id\": "+boardNICs+"}\n"),
		machines.Replace(countedFile, "body: {Name: Manager, ManagerType: BMC,", "body: {Name: Manager, ManagerType: BMC, UUID: "+
			strings.ToUpper(unitUUID)+", SerialNumber: N/A, Model: SYN-CRD-0001,"),
		machines.Replace(countedFile, `      MACAddress: "02:00:5E:00:00:08"`+"\n",
			`      MACAddress: "02:00:5E:00:00:08"`+"\n"+`      PermanentMACAddress: "02-00-5e-00-00-08"`+"\n"),
		machines.Replace(countedFile, "  - path: /redfish/v1/Managers\n", "  - path: "+boardNICs+"\n    style: bmc\n"+
			"    allow: GET\n    collection: {type: EthernetInterfaceCollection, name: Interfaces, members: ["+boardNICs+"/1, "+
			boardNICs+"/2]}\n"+nic("1", `MACAddress: "02:00:5E:00:10:01"`)+
			nic("2", `MACAddress: "02:00:5E:00:10:02", Status: {State: Enabled}`)+"  - path: /redfish/v1/Managers\n"),
	}
}

// patched sends the numbers and is the answer.
func patched(t *testing.T, r *replay, body string) operator.Numbers {
	t.Helper()
	code, got := adminSend(t, r.n, "PATCH", identityAt, body)
	var out operator.Numbers
	if err := json.Unmarshal([]byte(got), &out); code != 200 || err != nil {
		t.Fatalf("PATCH %s = %d %s", body, code, got)
	}
	return out
}

func ofResource(path, name, text string) string {
	return fmt.Sprintf(`{"resources":{%q:{%q:%q}}}`, path, name, text)
}

func shows(t *testing.T, what string, r *replay, want map[string]string) {
	t.Helper()
	for _, place := range slices.Sorted(maps.Keys(want)) {
		path, pointer, _ := strings.Cut(place, "#")
		if got := nodetest.ShownText(t, r, path, pointer); got != want[place] {
			t.Errorf("%s: %s is %q, want %q", what, place, got, want[place])
		}
	}
}

func TestIdentityChanged(t *testing.T) {
	bmcNIC := nodetest.TheOnlyLAN
	served := func(t *testing.T) *replay { return modelServed(t, levelRig(t, "counted", boarded()...)) }
	first := map[string]string{bmcNIC + "#/MACAddress": "02:00:5E:00:00:08",
		bmcNIC + "#/PermanentMACAddress": "02-00-5e-00-00-08",
		boardNICs + "/1#/MACAddress":     "02:00:5E:00:10:01", boardNICs + "/2#/MACAddress": "02:00:5E:00:10:02",
		"/redfish/v1#/UUID": unitUUID, countedOne + "#/UUID": unitUUID, countedBMC + "#/UUID": strings.ToUpper(unitUUID),
		countedOne + "#/SerialNumber": "SYN-SYS-0001", countedBMC + "#/SerialNumber": "N/A",
		countedBox + "#/SerialNumber": "SYN-CHS-0001", countedBox + "#/PartNumber": "CHS-100",
		cardAt + "#/SerialNumber": "SYN-CRD-0001", cardAt + "#/PartNumber": "CRD-300", countedBMC + "#/Model": "SYN-CRD-0001"}
	but := func(changed map[string]string) map[string]string {
		out := maps.Clone(first)
		maps.Copy(out, changed)
		return out
	}
	const next = "5e0c7a51-6d3e-4f82-9a17-c45e08d1f36b"
	for _, c := range []struct{ name, body, want string }{
		{"the BMC's own address, wherever it stands", ofResource(bmcNIC, "mac", "02:00:5e:00:40:01"),
			bmcNIC + "#/MACAddress=02:00:5E:00:40:01 " + bmcNIC + "#/PermanentMACAddress=02-00-5e-00-40-01"},
		{"an interface of the board, which no other follows", ofResource(boardNICs+"/1", "mac", "02:00:5E:00:50:01"),
			boardNICs + "/1#/MACAddress=02:00:5E:00:50:01"},
		{"a UUID that three resources have", ofResource(countedOne, "uuid", next),
			"/redfish/v1#/UUID=" + next + " " + countedOne + "#/UUID=" + next + " " +
				countedBMC + "#/UUID=" + strings.ToUpper(next)},
		{"a placeholder, at its place alone", ofResource(countedBMC, "serial", "SYN-BMC-0001"),
			countedBMC + "#/SerialNumber=SYN-BMC-0001"},
		{"a serial number that a row made of the capture shows", ofResource(countedOne, "serial", "SYN-SYS-0002"),
			countedOne + "#/SerialNumber=SYN-SYS-0002"},
		{"a model's number, at its place alone", ofResource(countedBox, "part-number", "CHS-200"),
			countedBox + "#/PartNumber=CHS-200"},
		{"a part's number by the path of a place that a row gives it", ofResource(cardAt, "serial", "SYN-CRD-0002"),
			cardAt + "#/SerialNumber=SYN-CRD-0002 " + countedBMC + "#/Model=SYN-CRD-0002"},
		{"a part's number by the part", `{"parts":{"card1":{"serial":"SYN-CRD-0002"}}}`,
			cardAt + "#/SerialNumber=SYN-CRD-0002 " + countedBMC + "#/Model=SYN-CRD-0002"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := served(t)
			changed := map[string]string{}
			for _, x := range strings.Fields(c.want) {
				place, text, _ := strings.Cut(x, "=")
				changed[place] = text
			}
			shows(t, "as it starts", r, first)
			before := adminRead[operator.MachineState](t, r.n, "machine").Seq
			snap := snapshotOf(t, r.n)
			patched(t, r, c.body)
			shows(t, "given", r, but(changed))
			told := adminRead[operator.MachineChanges](t, r.n, fmt.Sprintf("machine/changes?after=%d", before))
			if len(told.Changes) == 0 {
				t.Error("no change is told")
			}
			after := snapshotOf(t, r.n)
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
			shows(t, "a snapshot of before", r, first)
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", after)
			shows(t, "a snapshot of after", r, but(changed))
			// One started afresh from it knows of no such call.
			other := served(t)
			adminWant(t, other.n, 204, "POST", "/admin/v1/restore", after)
			shows(t, "a snapshot of after, in another run", other, but(changed))
			for _, act := range []string{"/admin/v1/controller/reset", "/admin/v1/controller/factory-default"} {
				adminWant(t, r.n, 204, "POST", act, `{"controller":"bmc"}`)
				r.clk.Advance(time.Hour)
				shows(t, act, r, but(changed))
			}
		})
	}
	t.Run("all that is read, sent back, changes nothing", func(t *testing.T) {
		r := served(t)
		patched(t, r, ofResource(bmcNIC, "mac", "02:00:5E:00:40:01"))
		all := adminRead[operator.Numbers](t, r.n, "machine/identity")
		if want := map[string]string{"mac": "02:00:5E:00:40:01"}; !maps.Equal(all.Resources[bmcNIC], want) ||
			all.Resources[countedOne]["uuid"] != unitUUID || all.Parts["card1"]["serial"] != "SYN-CRD-0001" ||
			all.Resources[cardAt]["serial"] != "" || all.Resources[cardAt]["part-number"] != "CRD-300" {
			t.Fatalf("the numbers are %+v", all)
		}
		body, err := json.Marshal(all)
		testkit.Must(t, err)
		before := adminRead[operator.MachineState](t, r.n, "machine")
		if got := patched(t, r, string(body)); !reflect.DeepEqual(got.Parts, all.Parts) {
			t.Errorf("the answer is %+v", got)
		}
		after := adminRead[operator.MachineState](t, r.n, "machine")
		if before.Seq != after.Seq || len(before.State) != len(after.State) {
			t.Errorf("the machine went from %d with %d keys to %d with %d", before.Seq, len(before.State), after.Seq,
				len(after.State))
		}
	})
	t.Run("the answer has the numbers of what was named, as they are then", func(t *testing.T) {
		r := served(t)
		got := patched(t, r, `{"parts":{"card1":{"serial":" SN-2 "}},"resources":{"`+countedOne+`":{"serial":"SYS-2"}}}`)
		want := operator.Numbers{Parts: map[string]map[string]string{"card1": {"serial": "SN-2"}},
			Resources: map[string]map[string]string{countedOne: {"serial": "SYS-2", "uuid": unitUUID}}}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("the answer is %+v, want %+v", got, want)
		}
	})
	t.Run("a refusal says which, never the text, and nothing of the call is done", func(t *testing.T) {
		r := served(t)
		before := adminRead[operator.MachineState](t, r.n, "machine").Seq
		of := func(path, name, text string) (body, want string) {
			return fmt.Sprintf(`{"parts":{"chassis":{"serial":"C-2"}},"resources":{%q:{%q:%q}}}`, path, name, text),
				fmt.Sprintf(`{"reason":"invalid","resource":%q,"name":%q}`, path, name)
		}
		ofPart := func(part, name string) string {
			return fmt.Sprintf(`{"reason":"invalid","part":%q,"name":%q}`, part, name)
		}
		refused := map[string]string{
			`{"parts":{"none":{"serial":"S-2"},"chassis":{"serial":"C-2"}}}`:       ofPart("none", "serial"),
			`{"parts":{"card1":{"uuid":"` + next + `"},"chassis":{"serial":"C"}}}`: ofPart("card1", "uuid"),
			`{"parts":{"card1":{"temp0":"41"}}}`:                                   ofPart("card1", "temp0"),
			`{"parts":{"card1":{"serial":"marked\nx"}}}`:                           ofPart("card1", "serial"),
			`{"parts":{"card1":{"serial":"A"}},"resources":{"` + cardAt + `":{"serial":"B"}}}`: `{"reason":"contradicted",` +
				`"resource":"` + cardAt + `","name":"serial"}`,
		}
		for _, x := range [][3]string{{"/redfish/v1/Managers/2", "serial", "S"}, {countedBMC, "mac", "02:00:5E:00:40:01"},
			{countedBMC, "name", "marked"}, {bmcNIC, "mac", "marked"}, {bmcNIC, "mac", "03:00:5E:00:40:01"},
			{countedOne, "uuid", "02:00:5E:00:40:01"}, {countedOne, "serial", " "}, {cardAt, "serial", "mar\nked"}} {
			body, want := of(x[0], x[1], x[2])
			refused[body] = want
		}
		for body, want := range refused {
			if code, got := adminSend(t, r.n, "PATCH", identityAt, body); code != 400 || got != want+"\n" {
				t.Errorf("PATCH %s = %d %s, want 400 %s", body, code, got, want)
			}
		}
		if after := adminRead[operator.MachineState](t, r.n, "machine").Seq; after != before {
			t.Errorf("the refused calls went from %d to %d", before, after)
		}
	})
	t.Run("IPMI has the BMC's address, and the texts of its inventory", func(t *testing.T) {
		r := served(t)
		lan := nodetest.LANOf(t, r.n)
		s := lan.Operates()
		mac := func() string {
			return fmt.Sprintf("% x", lan.Answers("the MAC address", s, 0, ipmitable.NetFnTransport, 0x02, 8, 5, 0, 0)[1:])
		}
		if got := mac(); got != "02 00 5e 00 00 08" {
			t.Fatalf("the MAC address is %s", got)
		}
		patched(t, r, `{"resources":{"`+bmcNIC+`":{"mac":"02:00:5E:00:40:01"},"`+countedBox+`":{"part-number":"CHS-200"}},`+
			`"parts":{"chassis":{"serial":"SYN-CHS-0009"}}}`)
		if got := mac(); got != "02 00 5e 00 40 01" {
			t.Errorf("the MAC address is %s after the call", got)
		}
		var inventory []byte
		for {
			m, err := s.Command(lan.Ctx, 0x0a, 0x11, 0, byte(len(inventory)), 0, 8)
			if err != nil || len(m.Data) < 2 {
				break
			}
			inventory = append(inventory, m.Data[1:]...)
		}
		for _, text := range []string{"CHS-200", "SYN-CHS-0009"} {
			if !strings.Contains(string(inventory), text) {
				t.Errorf("the inventory lacks %s", text)
			}
		}
	})
	t.Run("a card keeps its faults, and is the one that it was", func(t *testing.T) {
		r := served(t)
		adminWant(t, r.n, 204, "POST", "/admin/v1/machine/condition", `{"component":"card1","health":"warning"}`)
		adminWant(t, r.n, 204, "POST", "/admin/v1/machine/hold", `{"signal":"card1.temp0","value":"50"}`)
		before := adminRead[operator.MachineState](t, r.n, "machine").Seq
		patched(t, r, `{"parts":{"card1":{"serial":"SYN-CRD-0002"}}}`)
		for _, c := range adminRead[operator.MachineChanges](t, r.n, fmt.Sprintf("machine/changes?after=%d", before)).Changes {
			if !strings.HasSuffix(c.Key, "erial") && !strings.HasSuffix(c.Key, "SerialNumber") {
				t.Errorf("%s changed too", c.Key)
			}
		}
	})
	t.Run("nodes apart", func(t *testing.T) {
		nodes := replicasOf(t, levelRig(t, "counted", boarded()...), "lab")
		one, two := adminRead[operator.Numbers](t, nodes[0].n, "machine/identity"),
			adminRead[operator.Numbers](t, nodes[1].n, "machine/identity")
		if a, b := one.Resources[bmcNIC]["mac"], two.Resources[bmcNIC]["mac"]; a == "" || a == b || a == "02:00:5E:00:00:08" {
			t.Fatalf("the nodes' BMCs have %s and %s", a, b)
		}
		body, err := json.Marshal(one)
		testkit.Must(t, err)
		seq := adminRead[operator.MachineState](t, nodes[0].n, "machine").Seq
		patched(t, nodes[0], string(body))
		if now := adminRead[operator.MachineState](t, nodes[0].n, "machine").Seq; now != seq {
			t.Errorf("a node's own numbers sent back went from %d to %d", seq, now)
		}
		patched(t, nodes[0], ofResource(bmcNIC, "mac", "02:00:5E:00:40:01"))
		shows(t, "the first", nodes[0], map[string]string{bmcNIC + "#/MACAddress": "02:00:5E:00:40:01",
			bmcNIC + "#/PermanentMACAddress": "02-00-5e-00-40-01"})
		shows(t, "the second", nodes[1], map[string]string{bmcNIC + "#/MACAddress": two.Resources[bmcNIC]["mac"]})
	})
	t.Run("the guest and its cards have them at their next start", func(t *testing.T) {
		fs := hostsFaked(t)
		cfg := levelRig(t, "counted", boarded()...)
		cfg.Host = hostCfg(t).Host
		cfg.Host.StatePort = true
		r := modelServed(t, cfg)
		guest := fs.opened()[0].cfg
		if _, own := guest.Address("1"); own {
			t.Error("the address of an interface that was given none is told")
		}
		patched(t, r, `{"resources":{"`+boardNICs+`/1":{"mac":"02:00:5E:00:50:01"},"`+countedOne+`":{"serial":"SYS-2","uuid":"`+
			next+`"}},"parts":{"card1":{"serial":"SYN-CRD-0002"}}}`)
		if got, ok := guest.Address("1"); !ok || got != [6]byte{2, 0, 0x5e, 0, 0x50, 1} {
			t.Errorf("the card's address is %x, %v", got, ok)
		}
		if id := guest.Identity(); id.Serial != "SYS-2" || id.UUID != next {
			t.Errorf("the guest's identity is %+v", id)
		}
		if state, _ := guest.State(); state.All[statekey.Serial("card1").String()] != "SYN-CRD-0002" {
			t.Errorf("the guest is told %v", state.All)
		}
	})
	t.Run("an AC cycle, and an entry of the schedule", func(t *testing.T) {
		r := served(t)
		adminWant(t, r.n, 200, "POST", "/admin/v1/schedule/add", `{"after":"1s","act":"machine-identity","body":`+
			ofResource(bmcNIC, "mac", "02:00:5E:00:40:01")+`}`)
		want := map[string]string{bmcNIC + "#/MACAddress": "02:00:5E:00:40:01"}
		adminWant(t, r.n, 200, "POST", "/admin/v1/clock/advance", `{"by":"1s"}`)
		shows(t, "scheduled", r, want)
		adminWant(t, r.n, 204, "POST", "/admin/v1/machine/ac-cycle", `{"computer":"host"}`)
		r.clk.Advance(time.Hour)
		shows(t, "after an AC cycle", r, want)
	})
}

// A client's own setting of an address is over the hardware's, as one of a real controller, until the hardware is given
// another.
func TestIdentityUnderSetting(t *testing.T) {
	at := nodetest.TheOnlyLAN
	r := modelServed(t, levelRig(t, "counted",
		machines.Replace(countedSet, "stored-settings: {resources: [/redfish/v1/Managers/1]}",
			"stored-settings: {resources: [/redfish/v1/Managers/1, "+at+"]}"),
		machines.Replace(countedFile, "  - path: "+at+"\n    style: bmc\n    allow: GET\n",
			"  - path: "+at+"\n    style: bmc\n    allow: GET, PATCH\n")))
	sets := func(mac string) {
		t.Helper()
		if got := r.Fetch(t, "PATCH", at, `{"MACAddress":"`+mac+`"}`); got.Status/100 != 2 {
			t.Fatalf("a client's PATCH = %d", got.Status)
		}
		shows(t, "set by a client", r, map[string]string{at + "#/MACAddress": mac})
	}
	for _, mac := range []string{"02:00:5E:00:40:01", "02:00:5E:00:40:02"} {
		sets("02:00:5E:00:70:01")
		patched(t, r, ofResource(at, "mac", mac))
		shows(t, "given by the operator", r, map[string]string{at + "#/MACAddress": mac})
	}
	sets("02:00:5E:00:70:02")
}

// So it is at a place without a row that repeats a part's number.
func TestIdentityUnderSettingOfCopy(t *testing.T) {
	r := modelServed(t, levelRig(t, "counted", boarded()...))
	if got := r.Fetch(t, "PATCH", countedBMC, `{"Model":"a client's"}`); got.Status/100 != 2 {
		t.Fatalf("a client's PATCH = %d", got.Status)
	}
	shows(t, "set by a client", r, map[string]string{countedBMC + "#/Model": "a client's"})
	patched(t, r, `{"parts":{"card1":{"serial":"SYN-CRD-0002"}}}`)
	shows(t, "given by the operator", r, map[string]string{countedBMC + "#/Model": "SYN-CRD-0002"})
}

// Two parts whose serial numbers the capture has alike have one, by either's path and at a place without a row. A UUID that two
// have alike is each one's own, and a place without a row that shows it follows neither.
func TestIdentityOfTwoParts(t *testing.T) {
	const file, set = "machines/integrity.yaml", "platforms/integrity/controllers/bmc/L1.yaml"
	const uuid, next = "2b0c7a51-6d3e-4f82-9a17-c45e08d1f36b", "5e0c7a51-6d3e-4f82-9a17-c45e08d1f36b"
	const accel, card, box = "/redfish/v1/Systems/1/Processors/Accel1", "/redfish/v1/Chassis/1/NetworkAdapters/Nic1",
		"/redfish/v1/Chassis/1"
	const row = `  - {at: "` + card + `#/SerialNumber", source: "q:nic1.serial"}` + "\n"
	r := modelServed(t, levelRig(t, "integrity", machines.Replace(file, "SYN-ACC-0001", "SYN-NIC-0001"),
		machines.Replace(file, "body: {Name: Network Card,", "body: {Name: Network Card, UUID: "+uuid+","),
		machines.Replace(file, "      Name: Chassis\n", "      Name: Chassis\n      SerialNumber: SYN-NIC-0001\n"+
			"      UUID: "+uuid+"\n"),
		machines.Replace(set, row, row+`  - {at: "`+card+`#/UUID", source: "q:nic1.uuid"}`+"\n")))
	for i, path := range []string{accel, card, box} {
		text := fmt.Sprintf("SYN-NIC-000%d", i+2)
		patched(t, r, ofResource(path, "serial", text))
		shows(t, "given at "+path, r, map[string]string{accel + "#/SerialNumber": text, card + "#/SerialNumber": text,
			box + "#/SerialNumber": text})
	}
	patched(t, r, `{"parts":{"accel1":{"uuid":"`+next+`"}}}`)
	shows(t, "one part's", r, map[string]string{accel + "#/UUID": next, card + "#/UUID": uuid, box + "#/UUID": uuid})
}

// The firmware of an emulated BMC has the numbers of its own that its board has no place for.
func TestIdentityOfEmulated(t *testing.T) {
	cfg, p := emuRig(t, true, listing(0, nic{"a", `, MACAddress: "02:00:5E:00:10:01"`})...)
	e, _ := emuUp(t, cfg, p)
	if len(e.n.model.made.NumberedPaths()) == 0 {
		t.Fatal("the capture has no number")
	}
	if all := adminRead[operator.Numbers](t, e.n, "machine/identity"); len(all.Resources) != 0 {
		t.Errorf("the numbers told are %+v", all)
	}
	const at = nicsAt + "/a"
	if code, got := adminSend(t, e.n, "PATCH", identityAt, ofResource(at, "mac", "02:00:5E:00:40:01")); code != 409 ||
		got != `{"reason":"emulated-own-number","resource":"`+at+`","name":"mac"}`+"\n" {
		t.Errorf("PATCH = %d %s", code, got)
	}
}

// A number of a place goes from level to level with the machine, as a part's does.
func TestIdentityAcrossLevels(t *testing.T) {
	r := modelServed(t, levelRig(t, "levels", listing(0, nic{"a", `, MACAddress: "02:00:5E:00:10:01"`})...))
	patched(t, r, ofResource(nicsAt+"/a", "mac", "02:00:5E:00:40:01"))
	for _, bundle := range []string{"b2", "b1"} {
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"`+bundle+`"}`)
		shows(t, bundle, r, map[string]string{nicsAt + "/a#/MACAddress": "02:00:5E:00:40:01"})
	}
	if v, held := r.n.Machine().View().Value(statekey.Quantity(nicsAt + "/a#/MACAddress")); !held || v.Validity != machine.Valid {
		t.Errorf("the machine has %+v, %v", v, held)
	}
}

// The addresses of a card follow one of them, by whichever name it is given.
func TestIdentityOfCard(t *testing.T) {
	for name, body := range map[string]string{"the part": `{"parts":{"nic1":{"mac.P1":"02:00:5E:00:30:01"}}}`,
		"a path": ofResource("/redfish/v1/Systems/1/EthernetInterfaces/P1", "mac", "02:00:5E:00:30:01")} {
		t.Run(name, func(t *testing.T) {
			r := modelServed(t, modelledCfg(t, machines.Named(t, "integrity"), "b1"))
			first := numbersAt(t, r)
			patched(t, r, body)
			now := numbersAt(t, r)
			apart(t, "given", first, now, "q:nic1.mac.P1", "q:nic1.guid", "q:nic1.guid.P1", "q:nic1.guid.2")
			if now["q:nic1.guid.2"] != "02005e0300003002" || now["q:nic1.guid"] != "02005e0300003000" {
				t.Errorf("the numbers are %v", now)
			}
			adminWant(t, r.n, 204, "POST", "/admin/v1/machine/replace", `{"component":"nic1","serial":"SYN-NIC-0002"}`)
			apart(t, "a card replaced after it", now, numbersAt(t, r), cardsOwn...)
		})
	}
}

// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"bytes"
	"cmp"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/roost/identity"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/machine/vm"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
)

// The places that the integrity machine shows its network card's and its accelerator's numbers at, by their keys.
var partNumbers = map[string][]string{
	"q:nic1.serial":      {adapterAt + "#/SerialNumber"},
	"q:nic1.part-number": {adapterAt + "#/PartNumber"},
	"q:nic1.mac.P1": {"/redfish/v1/Systems/1/EthernetInterfaces/P1#/MACAddress",
		functionsAt + "/1#/Ethernet/PermanentMACAddress"},
	"q:nic1.guid":          {functionsAt + "/1#/InfiniBand/PermanentNodeGUID", functionsAt + "/2#/InfiniBand/PermanentNodeGUID"},
	"q:nic1.guid.P1":       {functionsAt + "/1#/InfiniBand/PermanentPortGUID"},
	"q:nic1.guid.2":        {functionsAt + "/2#/InfiniBand/PermanentPortGUID"},
	"q:accel1.serial":      {accelAt + "#/SerialNumber"},
	"q:accel1.part-number": {accelAt + "#/PartNumber"},
	"q:accel1.uuid":        {accelAt + "#/UUID"},
}

const (
	adapterAt   = "/redfish/v1/Chassis/1/NetworkAdapters/Nic1"
	functionsAt = adapterAt + "/NetworkDeviceFunctions"
	accelAt     = "/redfish/v1/Systems/1/Processors/Accel1"
)

// numbersAt is what r shows of each of them at its first place, which is the number that all its places show.
func numbersAt(t *testing.T, r *replay) map[string]string {
	t.Helper()
	out := map[string]string{}
	for key, places := range partNumbers {
		for _, place := range places {
			path, pointer, _ := strings.Cut(place, "#")
			var body any
			testkit.Must(t, json.Unmarshal(r.Fetch(t, "GET", path).Body, &body))
			for _, m := range strings.Split(pointer, "/")[1:] {
				body, _ = body.(map[string]any)[m]
			}
			text, _ := body.(string)
			was, seen := out[key]
			digits := identity.Digits(text)
			if text == "" || seen && text != was && (digits == "" || digits != identity.Digits(was)) {
				t.Fatalf("%s: %q, and %q elsewhere", place, text, was)
			}
			if !seen {
				out[key] = text
			}
		}
	}
	return out
}

func numberedCfg(t *testing.T) rig {
	t.Helper()
	cfg := modelledCfg(t, machines.Named(t, "integrity"), "b1")
	cfg.Host = &HostVM{Settings: vm.Settings{QEMU: "program", Memory: 512}, Directory: t.TempDir(), StatePort: true}
	return cfg
}

// apart requires is to differ from was at each of these keys, and nowhere else.
func apart(t *testing.T, what string, was, is map[string]string, keys ...string) {
	t.Helper()
	for k := range was {
		if (was[k] != is[k]) != slices.Contains(keys, k) {
			t.Errorf("%s: %s was %q and is %q", what, k, was[k], is[k])
		}
	}
}

var cardsOwn = []string{"q:nic1.serial", "q:nic1.mac.P1", "q:nic1.guid", "q:nic1.guid.P1", "q:nic1.guid.2"}

func TestPartIdentity(t *testing.T) {
	const replace = "/admin/v1/machine/replace"
	t.Run("T-MODEL-473", func(t *testing.T) {
		fs := hostsFaked(t)
		r := modelServed(t, numberedCfg(t))
		told := func(shown map[string]string) {
			t.Helper()
			state, _ := fs.opened()[0].cfg.State()
			for k, text := range shown {
				if state.All[k] != text {
					t.Errorf("the guest is told %s = %q, and Redfish shows %q", k, state.All[k], text)
				}
			}
		}
		first := numbersAt(t, r)
		told(first)
		before := adminRead[operator.MachineState](t, r.n, "machine").Seq
		adminWant(t, r.n, 204, "POST", replace, `{"component":"nic1","serial":"SYN-NIC-0002"}`)
		drawn := numbersAt(t, r)
		apart(t, "a card replaced", first, drawn, cardsOwn...)
		told(drawn)
		// That the card is a new one is told to no one, and the changes go on past it.
		const mark = "nic1.renewed"
		state, changes := adminRead[operator.MachineState](t, r.n, "machine"),
			adminRead[operator.MachineChanges](t, r.n, fmt.Sprintf("machine/changes?after=%d", before))
		guest, _ := fs.opened()[0].cfg.State()
		_, held := r.n.Machine().View().Value(mark)
		if _, tells := guest.All[mark]; !held || tells ||
			slices.ContainsFunc(state.State, func(v operator.MachineValue) bool { return v.Key == mark }) ||
			slices.ContainsFunc(changes.Changes, func(c operator.MachineChange) bool { return c.Key == mark }) ||
			len(changes.Changes) != len(cardsOwn) || changes.Seq != state.Seq {
			t.Errorf("a new card's mark is held: %v, or is told: %+v up to %d", held, changes, state.Seq)
		}
		adminWant(t, r.n, 204, "POST", replace, `{"component":"nic1","serial":"SYN-NIC-0003","identity":`+
			`{"mac.P1":"02:00:5E:00:30:01","guid":"02005e0300003000"}}`)
		if got := numbersAt(t, r); got["q:nic1.mac.P1"] != "02:00:5E:00:30:01" || got["q:nic1.guid"] != "02005e0300003000" {
			t.Errorf("a card stated: %v", got)
		}
		adminWant(t, r.n, 204, "POST", replace, `{"component":"nic1","serial":"SYN-NIC-0003",`+
			`"identity":{"part-number":"NIC-200"}}`)
		if got := numbersAt(t, r); got["q:nic1.part-number"] != "NIC-200" {
			t.Errorf("a card of another model: %v", got)
		}
		for _, bad := range []string{`{"part-number":" "}`, `{"serial":"X"}`,
			`{"mac.P2":"02:00:5E:00:30:02"}`, `{"mac.P1":"NIC-1"}`} {
			adminWant(t, r.n, 400, "POST", replace, `{"component":"nic1","serial":"SYN-NIC-0004","identity":`+bad+`}`)
		}
	})
	t.Run("a serial number that is not stated is drawn in the form of the old one, and the others with it", func(t *testing.T) {
		const serial = "q:nic1.serial"
		served := func() *replay { return modelServed(t, modelledCfg(t, machines.Named(t, "integrity"), "b1")) }
		r, twin := served(), served()
		first, seen := numbersAt(t, r), map[string]bool{}
		for i := range 3 {
			was, seq := numbersAt(t, r), adminRead[operator.MachineState](t, r.n, "machine").Seq
			seen[was[serial]] = true
			adminWant(t, r.n, 204, "POST", replace, `{"component":"nic1"}`)
			now := numbersAt(t, r)
			apart(t, "a card replaced", was, now, cardsOwn...)
			if seen[now[serial]] || !regexp.MustCompile(`^[A-Z]{3}-[A-Z]{3}-\d{4}$`).MatchString(now[serial]) {
				t.Errorf("card %d has the serial number %q, after %v", i, now[serial], seen)
			}
			told := adminRead[operator.MachineChanges](t, r.n, fmt.Sprintf("machine/changes?after=%d", seq)).Changes
			if !slices.ContainsFunc(told, func(c operator.MachineChange) bool {
				return c.Key == serial && c.Value != nil && *c.Value == now[serial]
			}) {
				t.Errorf("the changes do not tell of %s: %+v", now[serial], told)
			}
			adminWant(t, twin.n, 204, "POST", replace, `{"component":"nic1","serial":"`+now[serial]+`"}`)
			apart(t, "the same one stated", now, numbersAt(t, twin))
		}
		adminWant(t, r.n, 204, "POST", replace, `{"component":"nic1","identity":{"mac.P1":"02:00:5E:00:30:01"}}`)
		if got := numbersAt(t, r); got["q:nic1.mac.P1"] != "02:00:5E:00:30:01" || got["q:nic1.guid"] != "02005e0300003000" {
			t.Errorf("a card of which an address alone is stated has %v", got)
		}
		was := numbersAt(t, r)
		adminWant(t, r.n, 200, "POST", "/admin/v1/schedule/add",
			`{"after":"0s","act":"machine-replace","body":{"component":"nic1"}}`)
		apart(t, "replaced by the schedule", was, numbersAt(t, r), cardsOwn...)
		adminWant(t, r.n, 204, "POST", replace, `{"component":"nic1","serial":"`+first[serial]+`"}`)
		apart(t, "the first card again", first, numbersAt(t, r))
	})
	t.Run("a part that has no serial number is not replaced, stated or not", func(t *testing.T) {
		r := modelServed(t, levelRig(t, "relay"))
		for body, reason := range map[string]string{`{"component":"board"}`: "bad-body",
			`{"component":"board","serial":"S"}`: "invalid"} {
			adminWant(t, r.n, 400, "POST", replace, body, reason)
		}
	})
	t.Run("a restore gives the numbers of its snapshot, and those of the start where it holds none", func(t *testing.T) {
		r := modelServed(t, modelledCfg(t, machines.Named(t, "integrity"), "b1"))
		first, snap := numbersAt(t, r), snapshotOf(t, r.n)
		var older map[string]any
		testkit.Must(t, json.Unmarshal([]byte(snap), &older))
		stripped := 0
		withoutKeys(older, &stripped)
		if stripped == 0 {
			t.Fatal("the snapshot holds none of the numbers")
		}
		blob, err := json.Marshal(older)
		testkit.Must(t, err)
		for name, restored := range map[string]string{"a snapshot of before": string(blob), "a snapshot": snap} {
			adminWant(t, r.n, 204, "POST", replace, `{"component":"nic1","serial":"SYN-NIC-0005"}`)
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", restored)
			apart(t, name, first, numbersAt(t, r))
		}
	})
	t.Run("each place has its number in the notation that the capture has there", func(t *testing.T) {
		const file = "machines/integrity.yaml"
		nic, port := `MACAddress: "02:00:5E:00:20:01", LinkStatus`, `"02005e0300002001", PermanentNodeGUID: "02005e0300002000"`
		cfg := modelledCfg(t, machines.CraftedNamed(t, "integrity",
			machines.Replace(file, nic, `MACAddress: "02-00-5e-00-20-01", LinkStatus`),
			machines.Replace(file, port, `"02005e0300002001", PermanentNodeGUID: "0x0200:5E03:0000:2000"`)), "b1")
		shape := func(what string, r *replay) {
			t.Helper()
			for place, want := range map[string]string{
				"/redfish/v1/Systems/1/EthernetInterfaces/P1": `"MACAddress":"[0-9a-f]{2}(-[0-9a-f]{2}){5}"`,
				functionsAt + "/1": `"PermanentMACAddress":"[0-9A-F]{2}(:[0-9A-F]{2}){5}".*"PermanentNodeGUID":"` +
					`0x[0-9A-F]{4}(:[0-9A-F]{4}){3}"`,
				functionsAt + "/2": `"PermanentNodeGUID":"[0-9a-f]{16}"`,
			} {
				var body bytes.Buffer
				testkit.Must(t, json.Compact(&body, r.Fetch(t, "GET", place).Body))
				if !regexp.MustCompile(want).Match(body.Bytes()) {
					t.Errorf("%s: %s is %s, want %s", what, place, body.Bytes(), want)
				}
			}
		}
		for i, r := range append(replicasOf(t, cfg, "lab"), modelServed(t, cfg)) {
			first := numbersAt(t, r)
			shape("as it starts", r)
			adminWant(t, r.n, 204, "POST", replace, `{"component":"nic1","serial":"SYN-NIC-0002"}`)
			drawn := numbersAt(t, r)
			apart(t, "node "+strconv.Itoa(i), first, drawn, cardsOwn...)
			shape("a card replaced", r)
		}
	})
	t.Run("a place that pads a serial number pads that of a new part, on each replica", func(t *testing.T) {
		const file, set = "machines/integrity.yaml", "platforms/integrity/controllers/bmc/L1.yaml"
		cfg := modelledCfg(t, machines.CraftedNamed(t, "integrity",
			machines.Replace(file, "SerialNumber: SYN-NIC-0001", `Model: SYN-NIC-0001, SerialNumber: "SYN-NIC-0001      "`),
			machines.Replace(file, "      Name: Chassis\n", "      Name: Chassis\n      SerialNumber: \"SYN-CHS-0001    \"\n"),
			machines.Replace(set, "stated:\n", "stated:\n  - {at: \""+adapterAt+"#/Model\", source: \"q:nic1.serial\"}\n")), "b1")
		for _, r := range append(replicasOf(t, cfg, "lab"), modelServed(t, cfg)) {
			for _, serial := range []string{"", "SN-2", "SYN-NIC-0000000000003"} {
				if serial != "" {
					adminWant(t, r.n, 204, "POST", replace, `{"component":"nic1","serial":"`+serial+`"}`)
				}
				var body, chassis struct{ SerialNumber, Model string }
				testkit.Must(t, json.Unmarshal(r.Fetch(t, "GET", "/redfish/v1/Chassis/1").Body, &chassis))
				if text := chassis.SerialNumber; len(text) != 16 || !strings.HasSuffix(text, "    ") {
					t.Errorf("a number that no row binds is shown as %q", text)
				}
				testkit.Must(t, json.Unmarshal(r.Fetch(t, "GET", adapterAt).Body, &body))
				if want := fmt.Sprintf("%-18s", body.Model); body.SerialNumber != want || serial != "" && body.Model != serial {
					t.Errorf("replaced by %q: %q beside %q", serial, body.SerialNumber, body.Model)
				}
			}
		}
	})
	t.Run("each replica has its own numbers, and gives a new part others", func(t *testing.T) {
		cfg := numberedCfg(t)
		cfg.Host = nil
		nodes := replicasOf(t, cfg, "lab")
		one, two := numbersAt(t, nodes[0]), numbersAt(t, nodes[1])
		own := slices.Concat(cardsOwn, []string{"q:accel1.serial", "q:accel1.uuid"})
		apart(t, "two replicas", one, two, own...)
		for _, r := range nodes {
			adminWant(t, r.n, 204, "POST", replace, `{"component":"nic1","serial":"SYN-NIC-0002"}`)
		}
		drawn := numbersAt(t, nodes[1])
		apart(t, "a replica's card replaced", two, drawn, cardsOwn...)
		apart(t, "two replicas' new cards", numbersAt(t, nodes[0]), drawn, own[1:]...)
	})
}

// withoutKeys takes the parts' numbers but their serial numbers out of every object of v, and counts them.
func withoutKeys(v any, n *int) {
	switch v := v.(type) {
	case map[string]any:
		for k := range maps.Clone(v) {
			if partNumbers[k] != nil && !strings.HasSuffix(k, ".serial") {
				delete(v, k)
				*n++
				continue
			}
			withoutKeys(v[k], n)
		}
	case []any:
		for _, x := range v {
			withoutKeys(x, n)
		}
	}
}

// The address of the guest's card is the one that its interface shows as the process starts, and a move keeps the new part's.
func TestCardFollowsPart(t *testing.T) {
	own := mac(1)
	for text, member := range map[string]string{"02-00-5e-00-10-01": "MACAddress", "02005e001001": "PermanentMACAddress",
		"eth0 02:00:5e:00:10:01": "MACAddress"} {
		t.Run(text, func(t *testing.T) {
			changes := []machines.Change{machines.Replace("platforms/levels/hardware.yaml", "firmware: [image]}",
				"firmware: [image]}\n  card1: {kind: card}")}
			for _, level := range []string{"L1", "L2"} {
				set := "platforms/levels/controllers/bmc/" + level + ".yaml"
				changes = append(changes, machines.Replace(set, "source: host.power}",
					"source: host.power}\n  - {at: \""+nicsAt+"/a#/Name\", source: \"q:card1.serial\"}\n"+
						"  - {at: \""+nicsAt+"/a#/"+member+"\", source: \"q:card1.mac.a\"}"))
			}
			fs := hostsFaked(t)
			cfg := levelRig(t, "levels", append(changes, listing(0, nic{"a", ", " + member + `: "` + text + `"`},
				nic{"b", `, MACAddress: "02:00:5E:00:10:02"`})...)...)
			cfg.Host = hostCfg(t).Host
			r := modelServed(t, cfg)
			address := fs.opened()[0].cfg.Address
			reads := func(what string, want [6]byte) {
				t.Helper()
				if got, ok := address("a"); !ok || got != want {
					t.Errorf("%s: the card's address is %x, %v; want %x", what, got, ok, want)
				}
				if got, ok := address("b"); ok {
					t.Errorf("%s: that of an interface that no part has is read as %x", what, got)
				}
			}
			reads("as it starts", own)
			adminWant(t, r.n, 204, "POST", "/admin/v1/machine/replace", `{"component":"card1","serial":"S-2"}`)
			v, _ := r.n.Machine().View().Value(statekey.MAC("card1", "a"))
			_, number, _ := identity.In(v.Text, identity.MACDigits)
			hw, err := hex.DecodeString(identity.Digits(number))
			testkit.Must(t, err)
			if [6]byte(hw) == own {
				t.Fatal("the new card has the old one's address")
			}
			reads("replaced", [6]byte(hw))
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			reads("at another level", [6]byte(hw))
		})
	}
}

// A part keeps its numbers from level to level, whose rows and captures differ, and one that was replaced has others of all.
func TestPartAcrossLevels(t *testing.T) {
	const serial, address = "q:card1.serial", "q:card1.mac.a"
	members := map[string]string{serial: "Name", address: "MACAddress"}
	captured := map[string]map[string]string{"b1": {serial: "S-1", address: "02:00:5E:00:10:01"},
		"b2": {serial: "S-9", address: "02:00:5E:00:10:09"}}
	both, alone := []string{serial, address}, []string{serial}
	const move, update = "level", "machine/firmware"
	for name, c := range map[string]struct {
		one, two []string // what the rows of each level give
		first    string
		steps    []string
	}{
		"both, and none replaced":          {both, both, "b1", []string{move, move, update}},
		"from the second":                  {both, both, "b2", []string{move, move}},
		"fewer at the second":              {both, alone, "b1", []string{move, move}},
		"fewer, from the second":           {both, alone, "b2", []string{move, move}},
		"replaced where fewer are":         {both, alone, "b2", []string{"S-2", move, move, move}},
		"replaced there after a move":      {both, alone, "b1", []string{move, "S-2", move, move}},
		"replaced, and again where fewer":  {both, alone, "b1", []string{"S-2", move, "S-3", move}},
		"replaced where none is after it":  {both, nil, "b1", []string{"S-2", move, "S-3", move}},
		"the firmware's own update after":  {both, both, "b1", []string{"S-2", update, move}},
		"such an update to one with fewer": {both, alone, "b1", []string{"S-2", update, update}},
	} {
		t.Run(name, func(t *testing.T) {
			changes := []machines.Change{machines.Replace("platforms/levels/hardware.yaml", "firmware: [image]}",
				"firmware: [image]}\n  card1: {kind: card}"),
				machines.Replace(levelsFile, `PowerState: "On"`, `PowerState: "Off"`)}
			changes = append(changes, listing(0, nic{"a", ""})...)
			resource := "  - path: " + nicsAt + "/a\n"
			body := func(bundle string) string {
				return fmt.Sprintf("body: {Id: a, Name: %s, MACAddress: %q}", captured[bundle][serial], captured[bundle][address])
			}
			second := resource + "    when: [l2]\n    style: bmc\n    allow: GET\n    build: EthernetInterface\n" +
				"    version: v1_12_4\n    " + body("b2") + "\n"
			changes = append(changes, machines.Replace(levelsFile, "body: {Name: Interface, Id: a}", body("b1")),
				machines.Replace(levelsFile, resource, second+resource+"    when: [\"!l2\"]\n"))
			for level, keys := range map[string][]string{"L1": c.one, "L2": c.two} {
				rows := "source: host.power}"
				for _, k := range keys {
					rows += "\n  - {at: \"" + nicsAt + "/a#/" + members[k] + "\", source: \"" + k + "\"}"
				}
				changes = append(changes,
					machines.Replace("platforms/levels/controllers/bmc/"+level+".yaml", "source: host.power}", rows))
			}
			fs := hostsFaked(t)
			m := machines.CraftedNamed(t, "levels", changes...)
			started, err := nodetest.StartedRig(t, m, "", c.first, map[string][]string{"b2": {"l2"}}[c.first])
			testkit.Must(t, err)
			cfg := rig{Rig: started, Host: hostCfg(t).Host}
			cfg.Host.StatePort = true
			r := modelServed(t, cfg)

			at, held, was := c.first, map[string]string{}, ""
			judge := func(what string) {
				t.Helper()
				var body map[string]any
				testkit.Must(t, json.Unmarshal(r.Fetch(t, "GET", nicsAt+"/a").Body, &body))
				state, _ := fs.opened()[0].cfg.State()
				told := state.All
				for k, member := range members {
					shown, want := body[member], captured[at][k]
					if slices.Contains(map[string][]string{"b1": c.one, "b2": c.two}[at], k) {
						if held[k] == "" && was != "" { // drawn as the machine came to know of it
							held[k], _ = shown.(string)
							if held[k] == captured["b1"][k] || held[k] == captured["b2"][k] || held[k] == was {
								t.Errorf("%s: the new part has %s %s", what, k, held[k])
							}
						}
						want = cmp.Or(held[k], want)
						held[k] = want
						if told[k] != want {
							t.Errorf("%s: the guest is told %s = %q, want %q", what, k, told[k], want)
						}
					} else if text, tells := told[k]; tells {
						t.Errorf("%s: the guest is told %s = %q, which the level does not show", what, k, text)
					}
					if shown != want {
						t.Errorf("%s: Redfish shows %s %q, want %q", what, k, shown, want)
					}
				}
			}
			judge("as it starts")
			for _, step := range c.steps {
				next := map[string]string{"b1": "b2", "b2": "b1"}[at]
				switch step {
				case move:
					adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"`+next+`"}`)
					at = next
				case update:
					adminWant(t, r.n, 204, "POST", "/admin/v1/machine/firmware", `{"component":"bmc","firmware":"image",`+
						`"slot":"active","version":"IMG-ALPHA-STD-L`+next[1:]+`.bin"}`)
					at = next
				default:
					adminWant(t, r.n, 204, "POST", "/admin/v1/machine/replace", `{"component":"card1","serial":"`+step+`"}`)
					was = cmp.Or(held[address], captured[at][address])
					held = map[string]string{serial: step}
				}
				judge(step + " at " + at)
			}
		})
	}
}

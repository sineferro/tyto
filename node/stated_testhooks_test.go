// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node/nodetest"
)

// statedOf serves the nodes of reps on the integrity machine until the test ends.
func statedOf(t *testing.T, reps Replicas) []*replay {
	t.Helper()
	nodes, err := numberedCfg(t).Bind(t, reps, clock.NewDriven(epoch))
	testkit.Must(t, err)
	var out []*replay
	for _, n := range nodes {
		nodetest.Serving(t, n)
		out = append(out, &replay{Replay: nodetest.ReplayAt(t, n.RedfishAddr().String()), n: n})
	}
	return out
}

type given = map[int]map[string]map[string]string

// The numbers stated of a node's parts are those of its start at every place, and its own again when their serial number is.
func TestStatedNumbers(t *testing.T) {
	numbers := given{1: {"nic1": {"serial": "Real-nic-7",
		"mac.P1": "3c:6d:66:00:30:01", "part-number": "NIC-200"}}}
	want := map[string]string{"q:nic1.serial": "Real-nic-7", "q:nic1.part-number": "NIC-200",
		"q:nic1.mac.P1": "3C:6D:66:00:30:01",
		"q:nic1.guid":   "3c6d660300003000", "q:nic1.guid.P1": "3c6d660300003001", "q:nic1.guid.2": "3c6d660300003002"}
	for name, reps := range map[string]Replicas{"alone": {Count: 1},
		"of a deployment": {Count: 2, Deployment: "lab", Deployed: true}} {
		t.Run(name, func(t *testing.T) {
			fs := hostsFaked(t)
			plain := statedOf(t, reps)
			reps.Stated = numbers
			nodes := statedOf(t, reps)
			first := numbersAt(t, nodes[0])
			for k, was := range numbersAt(t, plain[0]) {
				if text, stated := want[k]; stated && first[k] != text || !stated && first[k] != was {
					t.Errorf("%s is %q, was %q and is stated as %q", k, first[k], was, text)
				}
			}
			if len(nodes) > 1 {
				apart(t, "the node that nothing is stated of", numbersAt(t, plain[1]), numbersAt(t, nodes[1]))
			}
			told, _ := fs.opened()[len(plain)].cfg.State()
			for k, text := range want {
				if told.All[k] != text {
					t.Errorf("the guest is told %s = %q, want %q", k, told.All[k], text)
				}
			}
			replace := func(serial string) map[string]string {
				t.Helper()
				adminWant(t, nodes[0].n, 204, "POST", "/admin/v1/machine/replace", `{"component":"nic1","serial":"`+serial+`"}`)
				return numbersAt(t, nodes[0])
			}
			second := replace("SYN-NIC-0002")
			apart(t, "a card replaced", first, second, cardsOwn...)
			apart(t, "the card of the start", first, replace("Real-nic-7"))
			apart(t, "the second card again", second, replace("SYN-NIC-0002"))
		})
	}
	t.Run("a snapshot brings back the card that it was taken with, on a node that nothing is stated of too", func(t *testing.T) {
		cfg := numberedCfg(t)
		cfg.Host = nil
		var nodes []*replay
		for _, reps := range []Replicas{{Count: 1, Stated: numbers}, {Count: 1}} {
			bound, err := cfg.Bind(t, reps, clock.NewDriven(epoch))
			testkit.Must(t, err)
			nodetest.Serving(t, bound[0])
			nodes = append(nodes, &replay{Replay: nodetest.ReplayAt(t, bound[0].RedfishAddr().String()), n: bound[0]})
		}
		first, start := numbersAt(t, nodes[0]), adminOf(t, nodes[0].n, "GET", "/admin/v1/snapshot")
		adminWant(t, nodes[0].n, 204, "POST", "/admin/v1/machine/replace", `{"component":"nic1","serial":"SYN-NIC-0002"}`)
		for _, r := range nodes {
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", start)
			apart(t, "a snapshot of the start", first, numbersAt(t, r))
		}
	})
}

// A serial number that a FRU inventory device of the node cannot hold is refused as one of the file, whether the device reads it
// by its key or at a place.
func TestStatedUnfit(t *testing.T) {
	const (
		set   = "platforms/counted/controllers/bmc/L1.yaml"
		byKey = `serialNumber: {source: "q:chassis.serial"}`
		card  = `  - {at: "/redfish/v1/Chassis/1/PCIeDevices/Card1#/`
		row   = card + `SerialNumber", source: "q:card1.serial"}` + "\n"
	)
	rig := modelledCfg(t, machines.CraftedNamed(t, "counted", machines.Replace(set, byKey, "serialNumber: {value: CHS-1}"),
		machines.Replace("machines/counted.yaml", "Name: Chassis\n      SerialNumber",
			"Name: At SYN-CHS-0001\n      SerialNumber"),
		machines.Replace(set, "custom: [{value: row A}]", `custom: [{source: "/redfish/v1/Chassis/1#/Name"}]`),
		machines.Replace(set, row, row+card+`PartNumber", source: "q:card1.part-number"}`+"\n")), "b1")
	for name, c := range map[string]struct {
		numbers map[string]map[string]string
		at      string
	}{
		"of a key": {map[string]map[string]string{"card1": {"serial": strings.Repeat("P", 64)}}, `node 2, "card1", "serial": `},
		"at a place": {map[string]map[string]string{"chassis": {"serial": "\u0394PLANTED"}},
			`node 2, "chassis", "serial": `},
		"at a place that has more beside it": {map[string]map[string]string{"chassis": {"serial": strings.Repeat("P", 61)}},
			`node 2, "chassis", "serial": `},
		"at a place that a row binds": {map[string]map[string]string{"card1": {"part-number": "P"}},
			`node 2, "card1", "part-number": `},
		"one that fits": {map[string]map[string]string{"chassis": {"serial": strings.Repeat("P", 60)}}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			nodes, err := rig.Bind(t, Replicas{Count: 2, Deployment: "lab",
				Deployed: true, Stated: given{2: c.numbers}}, clock.NewDriven(epoch))
			for _, n := range nodes {
				n.Close()
			}
			if c.at == "" {
				testkit.Must(t, err)
				return
			}
			stated, ok := errors.AsType[*StatedError](err)
			if !ok || !errors.Is(err, platform.ErrUnfit) || !strings.HasPrefix(stated.Error(), c.at) ||
				strings.Contains(err.Error(), "PLANTED") || strings.Contains(err.Error(), "controllers/") {
				t.Errorf("Bind = %v, want %v at %q", err, platform.ErrUnfit, c.at)
			}
		})
	}
}

func TestStatedRefused(t *testing.T) {
	const secret = "3c:6d:66:00:30:01"
	card := func(name, text string) given { return given{1: {"nic1": {name: text}}} }
	for name, c := range map[string]struct {
		given given
		want  error
		at    string
	}{
		"a node that the run has not": {given{3: {"nic1": {"mac.P1": secret}}}, ErrNoNode, "node 3: "},
		"a part that is not there":    {given{1: {"nic9": {"mac.P1": secret}}}, ErrNoPart, `node 1, "nic9": `},
		"a name that no row gives":    {card("mac.P2", secret), machine.ErrNoRow, `node 1, "nic1", "mac.P2": `},
		"a name that is no number's":  {card("firmware", secret), machine.ErrNoRow, `node 1, "nic1", "firmware": `},
		"a text that is no address":   {card("mac.P1", "PLANTED"), statekey.ErrNumber, `node 1, "nic1", "mac.P1": `},
		"zeros":                       {card("mac.P1", "00:00:00:00:00:00"), statekey.ErrNumber, `node 1, "nic1", "mac.P1": `},
		"a GUID's place, an address":  {card("guid", secret), statekey.ErrNumber, `node 1, "nic1", "guid": `},
		"a group's address":           {card("mac.P1", "3d:6d:66:00:30:01"), statekey.ErrGroup, `node 1, "nic1", "mac.P1": `},
		"a line break in a serial number": {card("serial", "PLANTED\nB"), statekey.ErrControl,
			`node 1, "nic1", "serial": `},
		"a serial number too long": {card("serial", "PLANTED"+strings.Repeat("x", 4090)), statekey.ErrLong,
			`node 1, "nic1", "serial": `},
		"a GUID made from a group's address": {card("guid.P1", "3d6d660300003001"), statekey.ErrGroup,
			`node 1, "nic1", "guid.P1": `},
		"a blank serial number": {card("serial", " "), statekey.ErrNumber, `node 1, "nic1", "serial": `},
		"one address of two nodes": {given{1: {"nic1": {"mac.P1": secret}}, 2: {"nic1": {"mac.P1": secret}}}, ErrTwice,
			`node 2, "nic1", "mac.P1": `},
		"one as an address and a GUID": {given{1: {"nic1": {"mac.P1": secret}}, 2: {"nic1": {"guid": "3c6d660300003001"}}},
			ErrTwice, `node 2, "nic1", "guid": `},
		"one of two ports": {given{1: {"nic1": {"guid.2": "3c6d660300003001", "guid.P1": "3c6d660300003001"}}}, ErrTwice,
			`node 1, "nic1", "guid.P1": `},
		"a card's GUID that is its port's too": {given{1: {"nic1": {"guid": "3c6d660300003001", "guid.P1": "3c6d660300003001",
			"mac.P1": secret}}}, nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			hostsFaked(t)
			nodes, err := numberedCfg(t).Bind(t, Replicas{Count: 2, Deployment: "lab", Deployed: true, Stated: c.given},
				clock.NewDriven(epoch))
			for _, n := range nodes {
				n.Close()
			}
			if !errors.Is(err, c.want) || err != nil && !strings.HasPrefix(err.Error(), c.at) {
				t.Fatalf("Bind = %v, want %v at %q", err, c.want, c.at)
			}
			if err != nil && slices.ContainsFunc([]string{secret, "PLANTED", "3d:6d", "3c6d"}, func(v string) bool {
				return strings.Contains(err.Error(), v)
			}) {
				t.Errorf("the refusal tells the value: %v", err)
			}
		})
	}
}

// On a node that shows its capture as it is but for what is stated, no address may be stated that another part has there still.
func TestStatedKept(t *testing.T) {
	t.Parallel()
	rig := modelledCfg(t, machines.CraftedNamed(t, "integrity", machines.Replace("platforms/integrity/controllers/bmc/L1.yaml",
		`"q:nic1.guid.2"`, `"q:accel1.guid.2"`)), "b1")
	const accel = "02:00:5E:00:20:02"
	for name, c := range map[string]struct {
		parts map[string]map[string]string
		drawn bool
		at    string // where it is refused
	}{
		"which another part has": {map[string]map[string]string{"nic1": {"mac.P1": accel}}, false,
			`node 1, "nic1", "mac.P1": `},
		"which it is given up by": {map[string]map[string]string{"nic1": {"mac.P1": accel},
			"accel1": {"guid.2": "02005e0300003002"}}, false, ""},
		"which is drawn for that part": {map[string]map[string]string{"nic1": {"mac.P1": accel}}, true, ""},
	} {
		t.Run("one "+name, func(t *testing.T) {
			nodes, err := rig.Bind(t, Replicas{Count: 1, Deployment: "lab", Deployed: c.drawn, Stated: given{1: c.parts}},
				clock.NewDriven(epoch))
			for _, n := range nodes {
				n.Close()
			}
			if c.at == "" && err != nil || c.at != "" && (!errors.Is(err, ErrKept) || !strings.HasPrefix(err.Error(), c.at)) {
				t.Errorf("Bind = %v, want a refusal at %q", err, c.at)
			}
		})
	}
}

// Where the capture has one serial number for two parts, the machine has it once, and a refusal names the part that has it.
func TestStatedShared(t *testing.T) {
	const file, stated = "machines/integrity.yaml", "stated:\n"
	rig := modelledCfg(t, machines.CraftedNamed(t, "integrity",
		machines.Replace(file, "SerialNumber: SYN-ACC-0001", "SerialNumber: SYN-NIC-0001"),
		machines.Replace(file, "Name: Chassis\n", "Name: Chassis\n      SerialNumber: SYN-CHS-0001\n"),
		machines.Replace("platforms/integrity/controllers/bmc/L1.yaml", stated,
			stated+`  - {at: "/redfish/v1/Chassis/1#/SerialNumber", source: "q:chassis.serial"}`+"\n")), "b1")
	_, err := rig.Bind(t, Replicas{Count: 1, Stated: given{1: {"accel1": {"serial": "Real-7"}}}}, clock.NewDriven(epoch))
	if want := `node 1, "accel1", "serial": ` + ErrShared.Error() + `: "nic1", "serial"`; !errors.Is(err, ErrShared) ||
		err.Error() != want {
		t.Errorf("Bind = %v, want %s", err, want)
	}
	nodes, err := rig.Bind(t, Replicas{Count: 1, Stated: given{1: {"nic1": {"serial": "Real-7"}}}}, clock.NewDriven(epoch))
	testkit.Must(t, err)
	nodetest.Serving(t, nodes[0])
	r := nodetest.ReplayAt(t, nodes[0].RedfishAddr().String())
	for _, path := range []string{"/redfish/v1/Systems/1/Processors/Accel1", "/redfish/v1/Chassis/1/NetworkAdapters/Nic1"} {
		if body := r.Fetch(t, "GET", path).Body; !strings.Contains(string(body), `"SerialNumber":"Real-7"`) {
			t.Errorf("%s shows %s", path, body)
		}
	}
}

// A place that no row names has the number that it shares with a part, and the refusal gives the place that wants a row.
func TestStatedSharedPlace(t *testing.T) {
	t.Parallel()
	rig := modelledCfg(t, machines.CraftedNamed(t, "integrity", machines.Replace("machines/integrity.yaml", "Name: Chassis\n",
		"Name: Chassis\n      SerialNumber: SYN-ACC-0001\n")), "b1")
	_, err := rig.Bind(t, Replicas{Count: 1, Stated: given{1: {"accel1": {"serial": "Real-7"}}}}, clock.NewDriven(epoch))
	if !errors.Is(err, ErrPlace) || !strings.HasSuffix(err.Error(), ": /redfish/v1/Chassis/1#/SerialNumber") {
		t.Errorf("Bind = %v, want %v and the place", err, ErrPlace)
	}
}

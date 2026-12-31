// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"errors"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/admitted"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/node/nodetest"
)

// boardedOf serves the nodes of reps on the counted machine with numbers of its board, until the test ends.
func boardedOf(t *testing.T, reps Replicas, clk clock.Clock) []*replay {
	t.Helper()
	nodes, err := levelRig(t, "counted", boarded()...).Bind(t, reps, clk)
	testkit.Must(t, err)
	var out []*replay
	for _, n := range nodes {
		nodetest.Serving(t, n)
		out = append(out, &replay{Replay: nodetest.ReplayAt(t, n.RedfishAddr().String()), n: n})
	}
	return out
}

const bmcNIC = countedBMC + "/EthernetInterfaces/1"

// boardGiven are numbers of the board, by path, and the places that show them, each as the capture writes the one there.
func boardGiven() (stated map[string]map[string]string, shown map[string]string) {
	const hw, uuid = "3c:6d:66:00:40:08", "7A1C9D2E-3A4B-4C5D-8E7F-0A1B2C3D4E5F"
	return map[string]map[string]string{bmcNIC: {"mac": hw}, countedOne: {"serial": "Real-sys-7", "uuid": uuid},
			countedBox: {"part-number": "Real-box-7"}, cardAt: {"serial": "Real-crd-7"}},
		map[string]string{bmcNIC + "#/MACAddress": "3C:6D:66:00:40:08", bmcNIC + "#/PermanentMACAddress": "3c-6d-66-00-40-08",
			countedOne + "#/SerialNumber": "Real-sys-7", countedOne + "#/UUID": strings.ToLower(uuid),
			countedBMC + "#/UUID": uuid, "/redfish/v1#/UUID": strings.ToLower(uuid),
			countedBox + "#/PartNumber": "Real-box-7", cardAt + "#/SerialNumber": "Real-crd-7",
			countedBMC + "#/Model": "Real-crd-7"}
}

// Numbers stated by the path of a resource are those of the start at each place that shows them, are what GET tells, and stay as
// those stated of a part do. What nothing is stated of is as it was.
func TestStatedByPath(t *testing.T) {
	stated, want := boardGiven()
	const other = boardNICs + "/1#/MACAddress"
	for name, reps := range map[string]Replicas{"alone": {Count: 1},
		"of a deployment":                {Count: 2, Deployment: "lab", Deployed: true},
		"the third node of one, by hand": {Count: 1, First: 3, Deployment: "lab", Deployed: true}} {
		t.Run(name, func(t *testing.T) {
			first := max(reps.First, 1)
			plain, clk := boardedOf(t, reps, clock.NewDriven(epoch)), clock.NewDriven(epoch)
			reps.Stated = given{first: stated}
			nodes := boardedOf(t, reps, clk)
			shows(t, "at the start", nodes[0], want)
			at, pointer, _ := strings.Cut(other, "#")
			shows(t, "not stated", nodes[0], map[string]string{other: nodetest.ShownText(t, plain[0], at, pointer)})
			told := toldNumbers(t, nodes[0].n)
			for path, numbers := range stated {
				for name, text := range numbers {
					got := told.Resources[path][name]
					if path == cardAt {
						got = told.Parts["card1"][name]
					}
					if !strings.EqualFold(got, text) {
						t.Errorf("GET has %q as %s of %s", got, name, path)
					}
				}
			}
			for i := 1; i < len(nodes); i++ {
				before, after := toldNumbers(t, plain[i].n), toldNumbers(t, nodes[i].n)
				if !maps.EqualFunc(before.Resources, after.Resources, maps.Equal[map[string]string, map[string]string]) {
					t.Errorf("node %d, which nothing is stated of, has %v, had %v", first+i, after.Resources, before.Resources)
				}
			}
			for _, call := range []string{"reset", "factory-default"} {
				adminWant(t, nodes[0].n, 204, "POST", "/admin/v1/controller/"+call, bmcBody)
				clk.Advance(time.Minute)
				shows(t, "after "+call, nodes[0], want)
			}
		})
	}
}

// A snapshot of such a start has the numbers, on a node that nothing is stated of too.
func TestStatedByPathKept(t *testing.T) {
	stated, want := boardGiven()
	nodes := append(boardedOf(t, Replicas{Count: 1, Stated: given{1: stated}}, clock.NewDriven(epoch)),
		boardedOf(t, Replicas{Count: 1}, clock.NewDriven(epoch))...)
	start := adminOf(t, nodes[0].n, "GET", "/admin/v1/snapshot")
	adminWant(t, nodes[0].n, 200, "PATCH", identityAt, ofResource(bmcNIC, "mac", nextAt))
	for i, r := range nodes {
		if i > 0 {
			delete(want, countedBMC+"#/Model") // a part's number where no row binds one, which --identity writes in the capture
		}
		adminWant(t, r.n, 204, "POST", "/admin/v1/restore", start)
		shows(t, "restored", r, want)
	}
}

func TestStatedByPathRefused(t *testing.T) {
	t.Parallel()
	const secret = "3c:6d:66:00:40:08"
	one := func(path, name, text string) given { return given{1: {path: {name: text}}} }
	for name, c := range map[string]struct {
		given given
		want  error
		at    string
	}{
		"a path that is not there": {one("/redfish/v1/Nope", "mac", secret), ErrNoText,
			`node 1, "/redfish/v1/Nope", "mac": `},
		"a name that is none":            {one(bmcNIC, "address", secret), ErrNoText, `node 1, "` + bmcNIC + `", "address": `},
		"a number that it does not show": {one(bmcNIC, "serial", "PLANTED"), ErrNoText, `node 1, "` + bmcNIC + `", "serial": `},
		"a text that is no address": {one(bmcNIC, "mac", "PLANTED"), statekey.ErrNumber,
			`node 1, "` + bmcNIC + `", "mac": `},
		"a group's address": {one(bmcNIC, "mac", "3d:6d:66:00:40:08"), statekey.ErrGroup, `node 1, "` + bmcNIC + `", "mac": `},
		"a part's number that is none": {one(cardAt, "serial", "PLANTED\n"), statekey.ErrControl,
			`node 1, "` + cardAt + `", "serial": `},
		"one address of two nodes": {given{1: {bmcNIC: {"mac": secret}}, 2: {boardNICs + "/1": {"mac": secret}}}, ErrTwice,
			`node 2, "` + boardNICs + `/1", "mac": `},
		"one address of two places": {given{1: {bmcNIC: {"mac": secret}, boardNICs + "/1": {"mac": secret}}}, ErrTwice,
			`node 1, "` + boardNICs + `/1", "mac": `},
		"two texts of one number": {given{1: {cardAt: {"serial": "PLANTED"}, "card1": {"serial": "PLANTED2"}}}, ErrBoth,
			`node 1, "card1", "serial": `},
		"two texts of one place's number": {given{1: {countedOne: {"uuid": "7a1c9d2e-3a4b-4c5d-8e7f-0a1b2c3d4e5f"},
			countedBMC: {"uuid": "8a1c9d2e-3a4b-4c5d-8e7f-0a1b2c3d4e5f"}}}, ErrBoth, `node 1, "` + countedOne + `", "uuid": `},
		"a text that the FRU inventory cannot hold": {one(countedBox, "part-number", "PLANTED"+strings.Repeat("x", 60)),
			platform.ErrUnfit, `node 1, "` + countedBox + `", "part-number": `},
		"one number by its part and by a path": {given{1: {cardAt: {"serial": "Real-7"},
			"card1": {"serial": "Real-7"}}}, nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			nodes, err := levelRig(t, "counted", boarded()...).Bind(t, Replicas{Count: 2, Deployment: "lab", Deployed: true,
				Stated: c.given}, clock.NewDriven(epoch))
			for _, n := range nodes {
				n.Close()
			}
			if !errors.Is(err, c.want) || err != nil && !strings.HasPrefix(err.Error(), c.at) {
				t.Fatalf("Bind = %v, want %v at %q", err, c.want, c.at)
			}
			for _, v := range []string{secret, "PLANTED", "3d:6d", "7a1c", "8a1c"} {
				if err != nil && strings.Contains(err.Error(), v) {
					t.Errorf("the refusal tells the value: %v", err)
				}
			}
		})
	}
	t.Run("a node without a machine", func(t *testing.T) {
		_, err := capturedCfg(t, machines.Named(t, "levels")).Bind(t, Replicas{Count: 1,
			Stated: one(admitted.LevelsSystem, "serial", "S")}, clock.NewDriven(epoch))
		if !errors.Is(err, ErrNoPart) {
			t.Errorf("Bind = %v, want %v", err, ErrNoPart)
		}
	})
}

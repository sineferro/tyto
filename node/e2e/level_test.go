// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/start/admission"
	"github.com/sineferro/roost/testing/admitted"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/belief"
	"github.com/sineferro/tyto/node"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/operator"
)

// leveller is how a node resolves another bundle of its platform tree.
type leveller = func(bundle string) (*admission.Resolved, error)

const (
	activeAt = "/redfish/v1/UpdateService/FirmwareInventory/Active"
	hostAt   = "/redfish/v1/Systems/Self"
)

// levelled serves the levels machine on b1, its levels one act away: the resolver is the roost's own, or what through
// makes of it.
func levelled(t *testing.T, through func(to leveller) leveller) *replay {
	t.Helper()
	return levelledOf(t, machines.Named(t, "levels"), through)
}

// levelledOf is levelled for machine m, served on its first bundle as its roost's reference capture gives it, as a served
// roost start is.
func levelledOf(t *testing.T, m *machines.M, through func(to leveller) leveller) *replay {
	t.Helper()
	return levelledIn(t, m.Roost, m.Machine.Platform, through)
}

// levelledIn is levelled for the platform tree of the roost at dir, served on its bundle b1.
func levelledIn(t *testing.T, dir, platform string, through func(to leveller) leveller) *replay {
	t.Helper()
	to := admitted.To(dir, admission.Request{Platform: platform})
	res, err := to("b1")
	testkit.Must(t, err)
	if through != nil {
		to = through(to)
	}
	cfg := rig{RedfishAddr: testkit.Loopback(), AdminAddr: testkit.Loopback(), AdminToken: adminSecret, Seed: []byte("level"),
		Accounts: []controller.Account{replayAccount}, Level: to}
	clk := clock.NewDriven(epoch)
	n, err := node.New(res, cfg.config(), clk)
	testkit.Must(t, err)
	nodetest.Serving(t, n)
	return &replay{Replay: nodetest.ReplayAt(t, n.RedfishAddr().String()), n: n, clk: clk, store: res.Store()}
}

// unfit is a resolver whose levels are of a platform that holds a computer the machine does not, which no state of the
// machine can be carried to.
func unfit(t *testing.T) func(leveller) leveller {
	t.Helper()
	m := machines.Named(t, "levels")
	dir := filepath.Join(t.TempDir(), "roost")
	testkit.Must(t, os.CopyFS(dir, os.DirFS(m.Roost)))
	hw := filepath.Join(dir, "platforms", "levels", "hardware.yaml")
	was, err := os.ReadFile(hw)
	testkit.Must(t, err)
	more := strings.Replace(string(was), "computers:\n", "computers:\n  spare: {}\n", 1)
	more = strings.Replace(more, "statechart:\n", "statechart:\n  spare: {regions: [power]}\n", 1)
	if more == string(was) {
		t.Fatal("the hardware could not be changed")
	}
	testkit.Must(t, os.WriteFile(hw, []byte(more), 0o600))
	to := admitted.To(dir, admission.Request{Platform: m.Machine.Platform})
	if _, err := to("b2"); err != nil {
		t.Fatalf("the unfit platform does not resolve: %v", err)
	}
	return func(leveller) leveller { return to }
}

// version is the firmware version the machine's image resource shows.
func (r *replay) version(t *testing.T) string {
	t.Helper()
	got := r.Fetch(t, "GET", activeAt)
	var body struct{ Version string }
	if got.Status != 200 || json.Unmarshal(got.Body, &body) != nil {
		t.Fatalf("GET %s = %d %q, want the image", activeAt, got.Status, got.Body)
	}
	return body.Version
}

func (r *replay) status(t *testing.T) operator.Validity {
	t.Helper()
	var doc struct {
		RunValidity operator.Validity `json:"runValidity"`
	}
	testkit.Must(t, json.Unmarshal([]byte(adminWant(t, r.n, 200, "GET", "/admin/v1/status", "")), &doc))
	return doc.RunValidity
}

func TestLevelAct(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-318", func(t *testing.T) {
		t.Run("after the act the node is at the bundle on the same addresses, and its status says so", func(t *testing.T) {
			r := levelled(t, nil)
			redfish, admin := r.n.RedfishAddr().String(), r.n.AdminAddr().String()
			if got := r.version(t); got != "IMG-ALPHA-STD-L1.bin" {
				t.Fatalf("at b1 the image is %s, want L1", got)
			}
			if f := r.status(t).Fixtures; len(f) != 1 || f[0].Level != "L1" {
				t.Fatalf("fixtures at b1 = %+v, want one at L1", f)
			}
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			if got := r.version(t); got != "IMG-ALPHA-STD-L2.bin" {
				t.Errorf("after the act the image is %s, want L2", got)
			}
			if f := r.status(t).Fixtures; len(f) != 1 || f[0].Level != "L2" {
				t.Errorf("fixtures after the act = %+v, want one at L2", f)
			}
			if r.n.RedfishAddr().String() != redfish || r.n.AdminAddr().String() != admin {
				t.Error("the node's addresses changed")
			}
		})
		t.Run("the machine's state is kept, but for the firmware the bundle states", func(t *testing.T) {
			r := levelled(t, nil)
			adminWant(t, r.n, 204, "POST", "/admin/v1/machine/firmware",
				`{"component":"bmc","firmware":"image","slot":"pending","version":"IMG-KEPT.bin"}`)
			off := r.Fetch(t, "POST", hostAt+"/Actions/ComputerSystem.Reset", `{"ResetType":"ForceOff"}`)
			if off.Status/100 != 2 {
				t.Fatalf("ForceOff = %d %q", off.Status, off.Body)
			}
			for range 60 {
				if strings.Contains(string(r.Fetch(t, "GET", hostAt).Body), `"Off"`) {
					break
				}
				r.clk.Advance(5 * time.Second)
			}
			const active = `"bmc.image.active":{"text":"IMG-ALPHA-STD-`
			was := adminWant(t, r.n, 200, "GET", "/admin/v1/snapshot", "")
			if strings.Count(was, active+`L1.bin"`) != 1 {
				t.Fatalf("the snapshot before the act holds no active L1 image: %.300s", was)
			}
			want := strings.Replace(was, active+`L1.bin"`, active+`L2.bin"`, 1)
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			if got := adminWant(t, r.n, 200, "GET", "/admin/v1/snapshot", ""); got != want {
				t.Errorf("the snapshot after the act is not the one before it with b2's image active: the state was not kept")
			}
			if got := r.Fetch(t, "GET", hostAt); !strings.Contains(string(got.Body), `"PowerState":"Off"`) {
				t.Errorf("after the act the host reads %q, want it off as it was left", got.Body)
			}
		})
		t.Run("the sessions and the pins are lost, the faults and the session timeout kept", func(t *testing.T) {
			r := levelled(t, nil)
			adminWant(t, r.n, 204, "PUT", "/admin/v1/controller/session-timeout", `{"seconds":45}`)
			adminWant(t, r.n, 200, "POST", "/admin/v1/protocol/faults/add",
				`{"kind":"reset","path":"/redfish/v1/NoSuchThing","probability":1}`)
			adminWant(t, r.n, 204, "POST", "/admin/v1/pins/set",
				`{"controller":"bmc","path":"`+activeAt+`","pointer":"/Version","value":"IMG-PINNED.bin"}`)
			if got := r.version(t); got != "IMG-PINNED.bin" {
				t.Fatalf("the pin shows %s", got)
			}
			before := redfishDo(t, r.n, "POST", sessionsAt, loginJSON(replayAccount), "Content-Type", "application/json")
			token := before.Header.Get("X-Auth-Token")
			if before.Status != 201 || token == "" {
				t.Fatalf("login = %d %q", before.Status, before.Body)
			}
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			if got := redfishDo(t, r.n, "GET", hostAt, "", "X-Auth-Token", token); got.Status != 401 {
				t.Errorf("a session made before the act reads %d, want 401", got.Status)
			}
			if got := r.version(t); got != "IMG-ALPHA-STD-L2.bin" || len(r.status(t).Pins) != 0 {
				t.Errorf("after the act the image is %s with pins %v, want the level's own and none", got, r.status(t).Pins)
			}
			if got := adminWant(t, r.n, 200, "GET", "/admin/v1/protocol/faults", ""); !strings.Contains(got, `"reset"`) {
				t.Errorf("the faults after the act are %s, want the one set before it", got)
			}
			fresh := redfishDo(t, r.n, "POST", sessionsAt, loginJSON(replayAccount), "Content-Type", "application/json")
			r.clk.Advance(46 * time.Second)
			if got := redfishDo(t, r.n, "GET", hostAt, "", "X-Auth-Token", fresh.Header.Get("X-Auth-Token")); got.Status != 401 {
				t.Errorf("a session made after the act is still good at 46s = %d, want the timeout kept at 45s", got.Status)
			}
		})
		t.Run("the request log carries across the move, nothing of it dropped", func(t *testing.T) {
			r := levelled(t, nil)
			r.version(t)
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			r.Fetch(t, "GET", hostAt)
			var paths []string
			for _, e := range requestsAt(t, r.n) {
				paths = append(paths, e.Path)
			}
			if !slices.Equal(paths, []string{activeAt, hostAt}) {
				t.Errorf("the request log after the act lists %v, want the read before it and the one after", paths)
			}
			if got := r.status(t).Dropped; got != 0 {
				t.Errorf("requests dropped across the act = %d, want none", got)
			}
		})
		t.Run("a move to the bundle the node is at changes nothing", func(t *testing.T) {
			r := levelled(t, nil)
			token := redfishDo(t, r.n, "POST", sessionsAt, loginJSON(replayAccount), "Content-Type", "application/json").
				Header.Get("X-Auth-Token")
			was := r.n.Capture()
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b1"}`)
			if got := redfishDo(t, r.n, "GET", hostAt, "", "X-Auth-Token", token); got.Status != 200 || r.n.Capture() != was {
				t.Errorf("after a move to its own bundle the session reads %d and the capture is replaced %v, want neither",
					got.Status, r.n.Capture() != was)
			}
		})
		t.Run("a bundle that answers for fewer relayed controllers is moved to, and the relay it serves answers there",
			func(t *testing.T) {
				m := machines.Named(t, "pair")
				const nearAt = "/redfish/v1/UpdateService/FirmwareInventory/Near_0"
				r := levelledOf(t, m, nil)
				adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
				if f := r.status(t).Fixtures; !slices.ContainsFunc(f, func(x operator.Fixture) bool {
					return x.Controller == "bmc" && x.Level == "L2"
				}) {
					t.Errorf("after the act the fixtures are %+v, want the BMC at L2", f)
				}
				if got := r.Fetch(t, "GET", nearAt); got.Status != 200 || !strings.Contains(string(got.Body), `"2.0"`) {
					t.Errorf("after the act the near controller's inventory reads %d %.200s, want its version", got.Status,
						got.Body)
				}
				if got := r.Fetch(t, "GET", m.System()); got.Status != 200 {
					t.Errorf("after the act the system reads %d, want 200", got.Status)
				}
			})
	})
	t.Run("T-MODEL-319", func(t *testing.T) {
		for _, c := range []struct {
			name, bundle string
			code         int
			reason       string
			level        func(leveller) leveller
			goes         string // a bundle that the node still moves to after the refusal
		}{
			{"a bundle the tree lacks is refused, and the node is as it was", "b9", 400, "no-bundle", nil, "b2"},
			{"a bundle that admission refuses is refused, and the node is as it was", "b3", 400, "bundle-refused",
				func(to leveller) leveller {
					return func(bundle string) (*admission.Resolved, error) {
						if bundle == "b3" {
							return nil, admission.Refuse(admission.KindCapture, nil)
						}
						return to(bundle)
					}
				}, "b2"},
			{"a bundle the machine's state does not fit is a conflict, and the node is as it was", "b2", 409, "bundle-snapshot",
				unfit(t), ""},
		} {
			t.Run(c.name, func(t *testing.T) {
				r := levelled(t, c.level)
				token := tokenOf(t, r)
				adminWant(t, r.n, c.code, "POST", "/admin/v1/level", `{"bundle":"`+c.bundle+`"}`, c.reason)
				if got, at := readWith(t, r, hostAt, token), r.version(t); got != 200 || at != "IMG-ALPHA-STD-L1.bin" {
					t.Errorf("after the refused act the session reads %d and the image %s, want both as they were", got, at)
				}
				if c.goes != "" {
					adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"`+c.goes+`"}`)
				}
			})
		}
		t.Run("a node that replays has no such act", func(t *testing.T) {
			m := machines.Named(t, "levels")
			cfg := capturedCfg(t, m)
			cfg.Level = func(string) (*admission.Resolved, error) {
				t.Error("a replay resolved a level")
				return nil, nil
			}
			r := modelServed(t, cfg)
			adminWant(t, r.n, 404, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		})
	})
}

func TestLevelDark(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-328", func(t *testing.T) {
		t.Run("a controller the new level does not serve is dark, and a level that serves it again gives its state back",
			func(t *testing.T) {
				const dimm = "/redfish/v1/Systems/Far_0/Memory/Dimm_2"
				const at = "path: " + dimm + "\n    when: [\"!dark-far\"]\n    style: far\n    allow: GET"
				dir := machines.Crafted(t, machines.Replace("platforms/pair/controllers/far/L1.yaml", "capturedIn: bmc/L1\n",
					"capturedIn: bmc/L1\ncapabilities:\n"+
						"  stored-settings: {pointers: [{pointer: /CapacityMiB, kind: number}]}\n"),
					machines.Replace("machines/pair.yaml", at+"\n", at+", PATCH\n"))
				r := levelledIn(t, dir, "pair", nil)
				if got := r.Fetch(t, "PATCH", dimm, `{"CapacityMiB":4096}`); got.Status/100 != 2 {
					t.Fatalf("PATCH of the far controller's setting = %d %.200s", got.Status, got.Body)
				}
				if got := r.status(t).Dark; len(got) != 0 {
					t.Fatalf("at b1 status shows %v dark, want none", got)
				}
				adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
				if got := r.status(t).Dark; !slices.Equal(got, []string{"far"}) {
					t.Errorf("at b2 status shows %v dark, want the far controller", got)
				}
				if got := r.Fetch(t, "GET", dimm).Status; got == 200 {
					t.Error("at b2 the far controller's setting answers 200, want it dark")
				}
				adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b1"}`)
				if got := r.status(t).Dark; len(got) != 0 {
					t.Errorf("back at b1 status shows %v dark, want none", got)
				}
				got := r.Fetch(t, "GET", dimm)
				if got.Status != 200 || !strings.Contains(string(got.Body), `"CapacityMiB":4096`) {
					t.Errorf("back at b1 the far controller's setting reads %d %.200s, want the value written before", got.Status,
						got.Body)
				}
			})
		for what, c := range map[string]struct {
			dark   string // the far controller's level at b2, where it is dark
			clears bool
			back   string // the bundle that serves it again
			want   []string
		}{
			"on other firmware as it comes back finds its log empty":     {"L1", true, "b3", []string{"1"}},
			"that changed firmware as it went dark finds its log empty":  {"L2", true, "b3", []string{"1"}},
			"on the same firmware keeps its log":                         {"L1", true, "b1", []string{"1", "2", "3"}},
			"whose log no firmware clears keeps it as its firmware does": {"L2", false, "b3", []string{"1", "2", "3"}},
		} {
			t.Run("a controller that was dark "+what, func(t *testing.T) {
				t.Parallel()
				r := modelServed(t, levelRig(t, "pair", farLogged(c.dark, c.clears)...))
				note := func() {
					t.Helper()
					adminWant(t, r.n, 204, "POST", "/admin/v1/controller/log", `{"controller":"far","log":"sel","entry":"note"}`)
				}
				note()
				adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
				if got := r.status(t).Dark; !slices.Equal(got, []string{"far"}) {
					t.Fatalf("at b2 status shows %v dark, want the far controller", got)
				}
				adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"`+c.back+`"}`)
				note()
				var log struct {
					Members []struct {
						ID string `json:"@odata.id"`
					}
				}
				got := r.Fetch(t, "GET", "/redfish/v1/Systems/Far_0/LogServices/Log1/Entries")
				testkit.Must(t, json.Unmarshal(got.Body, &log))
				var ids []string
				for _, m := range log.Members {
					ids = append(ids, m.ID[strings.LastIndex(m.ID, "/")+1:])
				}
				if !slices.Equal(ids, c.want) {
					t.Errorf("with a note since, the log lists %q, want %q", ids, c.want)
				}
			})
		}
	})
}

// farLogged is the changes that give the pair's far controller a log that a change of its firmware clears where clears says so,
// and a bundle b3 that serves the far controller at a level L2 of its own; at b2, where it is dark, it is at the level dark.
func farLogged(dark string, clears bool) []machines.Change {
	const service = "/redfish/v1/Systems/Far_0/LogServices/Log1"
	logs := "capabilities:\n  event-log:\n    logs:\n      sel:\n        service: " + service +
		"\n        capacity: 4\n        full: wrap\n        firmwareClears: " + strconv.FormatBool(clears) + "\n" +
		"        entries:\n          note: {entryType: Oem, severity: OK, message: Operator note}\n"
	const far = "platforms/pair/controllers/far/L1.yaml"
	const res = "  - path: %s\n    when: [\"!dark-far\"]\n    style: far\n    allow: GET\n"
	const system = "  - path: /redfish/v1/Systems/Far_0\n"
	return []machines.Change{
		machines.Replace("machines/pair.yaml", system, fmt.Sprintf(res, "/redfish/v1/Systems/Far_0/LogServices")+
			"    collection: {type: LogServiceCollection, name: Logs, members: ["+service+"]}\n"+
			fmt.Sprintf(res, service)+"    build: LogService\n    version: v1_9_0\n"+
			"    body: {Name: Log, Entries: {\"@odata.id\": "+service+"/Entries}}\n"+
			fmt.Sprintf(res, service+"/Entries")+
			"    collection: {type: LogEntryCollection, name: Entries, members: ["+service+"/Entries/1]}\n"+
			fmt.Sprintf(res, service+"/Entries/1")+"    build: LogEntry\n    version: v1_15_0\n"+
			"    body: {Name: Entry 1, EntryType: Event, Severity: OK, Message: Captured}\n"+system),
		machines.Replace("machines/pair.yaml", "      Memory: {\"@odata.id\": /redfish/v1/Systems/Far_0/Memory}\n",
			"      Memory: {\"@odata.id\": /redfish/v1/Systems/Far_0/Memory}\n"+
				"      LogServices: {\"@odata.id\": /redfish/v1/Systems/Far_0/LogServices}\n"),
		machines.Replace(far, "capturedIn: bmc/L1\n", "capturedIn: bmc/L1\n"+logs),
		machines.Write("platforms/pair/controllers/far/L2.yaml", "apiVersion: roost/v1\nkind: ControllerSet\n"+
			"templatesFrom: far/L1\n"+logs+
			"stated:\n  - {at: \"/redfish/v1/UpdateService/FirmwareInventory/Far_0#/Version\", source: farfw.fw.active}\n"),
		machines.Replace("platforms/pair/topology.yaml", "far: {exposed: [], levels: [L1]}",
			"far: {exposed: [], levels: [L1, L2]}"),
		machines.Replace("platforms/pair/bundles/b2.yaml", "far: L1", "far: "+dark),
		machines.Write("platforms/pair/bundles/b3.yaml", "apiVersion: roost/v1\nkind: Bundle\n"+
			"controllers: {bmc: L1, near: L1, far: L2}\n"+
			"components: {bmc.image: PAIR-ALPHA-STD-L1.img, relay-controller.fw: \"3.0\"}\n"),
	}
}

// deferredOf is the effects the BMC holds deferred, as the operator's status reports them.
func (r *replay) deferredOf(t *testing.T) []belief.Deferred {
	t.Helper()
	var doc struct {
		Desync struct{ Controllers []belief.Report } `json:"desync"`
	}
	testkit.Must(t, json.Unmarshal([]byte(adminWant(t, r.n, 200, "GET", "/admin/v1/status", "")), &doc))
	if len(doc.Desync.Controllers) != 1 || doc.Desync.Controllers[0].Controller != "bmc" {
		t.Fatalf("status desync lists %+v, want the BMC alone", doc.Desync.Controllers)
	}
	return doc.Desync.Controllers[0].Deferred
}

// armedOff arms the BMC's next power-off, and gives the id of its entry.
func armedOff(t *testing.T, r *replay) int {
	t.Helper()
	var got struct{ ID int }
	testkit.Must(t, json.Unmarshal([]byte(adminWant(t, r.n, 200, "POST", "/admin/v1/desync/arm",
		`{"controller":"bmc","effect":"power-off"}`)), &got))
	return got.ID
}

// powerWithin fails unless the host reads state within a minute of node time.
func (r *replay) powerWithin(t *testing.T, state string) {
	t.Helper()
	for range 12 {
		if strings.Contains(string(r.Fetch(t, "GET", hostAt).Body), `"PowerState":"`+state+`"`) {
			return
		}
		r.clk.Advance(5 * time.Second)
	}
	t.Errorf("the host reads %.200s, want it %s", r.Fetch(t, "GET", hostAt).Body, state)
}

func TestLevelDesync(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-329", func(t *testing.T) {
		t.Run("an effect deferred before the act lands at its event after it", func(t *testing.T) {
			const rule = "  reset: {acts: {\"On\": on, ForceOff: off, ForceRestart: restart}}\n"
			const desync = rule + "  desync: {effects: [{effect: power-off, outcome: deferred, until: host-reset}]}\n"
			dir := machines.Crafted(t, machines.Replace("platforms/levels/controllers/bmc/L1.yaml", rule, desync),
				machines.Replace("platforms/levels/controllers/bmc/L2.yaml", rule, desync))
			r := levelledIn(t, dir, "levels", nil)
			reset := hostAt + "/Actions/ComputerSystem.Reset"
			adminWant(t, r.n, 200, "POST", "/admin/v1/desync/arm", `{"controller":"bmc","effect":"power-off"}`)
			if got := r.Fetch(t, "POST", reset, `{"ResetType":"ForceOff"}`); got.Status/100 != 2 {
				t.Fatalf("ForceOff = %d %.200s", got.Status, got.Body)
			}
			last := armedOff(t, r)
			adminWant(t, r.n, 204, "POST", "/admin/v1/desync/clear", fmt.Sprintf(`{"id":%d}`, last))
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			if got := r.version(t); got != "IMG-ALPHA-STD-L2.bin" {
				t.Fatalf("after the act the image is %s, want L2", got)
			}
			if got := armedOff(t, r); got <= last {
				t.Errorf("an entry armed after the act has id %d, want one past the %d armed before it", got, last)
			}
			adminWant(t, r.n, 204, "POST", "/admin/v1/desync/clear", `{"all":true}`)
			if got := r.deferredOf(t); len(got) != 1 || got[0].Effect != "power-off" || got[0].Until != "host-reset" {
				t.Fatalf("at b2 the BMC holds %+v deferred, want the power-off until a host reset", got)
			}
			r.powerWithin(t, "On")
			if got := r.Fetch(t, "POST", reset, `{"ResetType":"ForceRestart"}`); got.Status/100 != 2 {
				t.Fatalf("ForceRestart = %d %.200s", got.Status, got.Body)
			}
			r.powerWithin(t, "Off")
			if got := r.deferredOf(t); len(got) != 0 {
				t.Errorf("after the host reset the BMC still holds %+v deferred, want the power-off landed", got)
			}
			if got := r.Fetch(t, "POST", reset, `{"ResetType":"On"}`); got.Status/100 != 2 {
				t.Fatalf("On = %d %.200s", got.Status, got.Body)
			}
			r.powerWithin(t, "On")
			if got := r.Fetch(t, "POST", reset, `{"ResetType":"ForceRestart"}`); got.Status/100 != 2 {
				t.Fatalf("the second ForceRestart = %d %.200s", got.Status, got.Body)
			}
			r.powerWithin(t, "On") // a power-off carried twice would land again here
		})
	})
}

// heldOf is the durable state of each controller in a snapshot, raw, by its id.
func heldOf(t *testing.T, snap string) map[string]string {
	t.Helper()
	var cs map[string]json.RawMessage
	testkit.Must(t, json.Unmarshal([]byte(controllersOf(t, snap)), &cs))
	out := map[string]string{}
	for id, d := range cs {
		out[id] = string(d)
	}
	return out
}

// withDesync is snap with a desync member that holds heldState for controller id.
func withDesync(t *testing.T, snap, id string) string {
	t.Helper()
	return withDesyncOf(t, snap, id, heldState)
}

// without is snap with nothing of the durable state of controller id.
func without(t *testing.T, snap, id string) string {
	t.Helper()
	held := controllersOf(t, snap)
	var cs map[string]json.RawMessage
	testkit.Must(t, json.Unmarshal([]byte(held), &cs))
	delete(cs, id)
	b, err := json.Marshal(cs)
	testkit.Must(t, err)
	return strings.Replace(snap, held, string(b), 1)
}

// withHeld is snap with the durable state of controller id replaced by d.
func withHeld(t *testing.T, snap, id, d string) string {
	t.Helper()
	var top map[string]json.RawMessage
	testkit.Must(t, json.Unmarshal([]byte(snap), &top))
	cs := map[string]json.RawMessage{}
	testkit.Must(t, json.Unmarshal(top["controllers"], &cs))
	cs[id] = json.RawMessage(d)
	b, err := json.Marshal(cs)
	testkit.Must(t, err)
	top["controllers"] = b
	out, err := json.Marshal(top)
	testkit.Must(t, err)
	return string(out)
}

func TestLevelDarkRestore(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-327", func(t *testing.T) {
		t.Run("a restore holds a dark controller's state aside; a level that cannot hold it conflicts", func(t *testing.T) {
			r := modelServed(t, levelRig(t, "pair"))
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			snap := snapshotOf(t, r.n)
			stored := `{"store":[],"reports":[],"lockdown":true,"accounts":[],"nextAccount":0}`
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", withHeld(t, snap, "far", stored))
			adminWant(t, r.n, 409, "POST", "/admin/v1/level", `{"bundle":"b1"}`, "bundle-snapshot")
			if got := darkOf(t, r.n); !slices.Equal(got, []string{"far"}) {
				t.Errorf("after the refused act status shows %v dark, want the far controller", got)
			}
			if f := r.n.Validity().Fixtures; len(f) == 0 || !strings.Contains(f[0].Level, "L2") {
				t.Errorf("after the refused act the fixtures are %+v, want the node at b2", f)
			}
			if got := heldOf(t, snapshotOf(t, r.n))["far"]; got != stored {
				t.Errorf("after the refused act the far controller is held as %s, want %s", got, stored)
			}
			adminWant(t, r.n, 400, "POST", "/admin/v1/restore", withHeld(t, snap, "near",
				`{"store":[{"path":"/redfish/v1/NoSuchThing","pointer":"/A","value":1}],"reports":[],"lockdown":false,`+
					`"accounts":[],"nextAccount":0}`), "not-snapshot")
			adminWant(t, r.n, 400, "POST", "/admin/v1/restore", without(t, snap, "near"), "not-snapshot") // the level serves it
		})
		t.Run("what a dark controller holds out of step is held aside with it, and a level serving it without desync "+
			"conflicts", func(t *testing.T) {
			r := modelServed(t, levelRig(t, "pair"))
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			snap := snapshotOf(t, r.n)
			adminWant(t, r.n, 400, "POST", "/admin/v1/restore", withDesync(t, snap, "near"), "not-snapshot")
			adminWant(t, r.n, 400, "POST", "/admin/v1/restore", withDesync(t, without(t, snap, "far"), "far"), "not-snapshot")
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", withDesync(t, snap, "far"))
			var top struct{ Desync map[string]json.RawMessage }
			testkit.Must(t, json.Unmarshal([]byte(snapshotOf(t, r.n)), &top))
			if got := string(top.Desync["far"]); len(top.Desync) != 1 || got != heldState {
				t.Errorf("the snapshot holds %d controllers' desync, the far one's %s; want the far one's alone, as restored",
					len(top.Desync), got)
			}
			adminWant(t, r.n, 409, "POST", "/admin/v1/level", `{"bundle":"b1"}`, "bundle-snapshot")
		})
	})
}

// armOf arms effect of controller on n, and gives the id of its entry.
func armOf(t *testing.T, n served, controller, effect string) int {
	t.Helper()
	var got struct{ ID int }
	testkit.Must(t, json.Unmarshal([]byte(adminWant(t, n, 200, "POST", "/admin/v1/desync/arm",
		`{"controller":"`+controller+`","effect":"`+effect+`"}`)), &got))
	return got.ID
}

// withDesyncOf is snap with a desync member holding state for controller id.
func withDesyncOf(t *testing.T, snap, id, state string) string {
	t.Helper()
	var top map[string]json.RawMessage
	testkit.Must(t, json.Unmarshal([]byte(snap), &top))
	top["desync"] = json.RawMessage(`{"` + id + `":` + state + `}`)
	out, err := json.Marshal(top)
	testkit.Must(t, err)
	return string(out)
}

func TestLevelDesyncHistory(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-330", func(t *testing.T) {
		const offDropped = `{effect: power-off, outcome: dropped, pattern: {every: 1}}`
		const reset = levelsHost + "/Actions/ComputerSystem.Reset"
		forceOff := func(t *testing.T, r *replay) {
			t.Helper()
			if got := r.Fetch(t, "POST", reset, `{"ResetType":"ForceOff"}`); got.Status/100 != 2 {
				t.Fatalf("ForceOff = %d %.200s", got.Status, got.Body)
			}
		}
		t.Run("the history of a rule the new level lacks is dropped, and the move made", func(t *testing.T) {
			r := modelServed(t, levelRig(t, "levels", desyncing(levelsL1, offDropped)))
			forceOff(t, r)
			if got := desyncByName(t, r.n)["bmc"]; got.Dropped != 1 {
				t.Fatalf("after a ForceOff the BMC reports %+v, want it dropped", got)
			}
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			if got := desyncByName(t, r.n); len(got) != 0 {
				t.Errorf("at a level without desync status reports %+v, want none", got)
			}
		})
		t.Run("an entry armed of a rule the new level lacks conflicts", func(t *testing.T) {
			r := modelServed(t, levelRig(t, "levels", desyncing(levelsL1, offDropped)))
			armOf(t, r.n, "bmc", "power-off")
			adminWant(t, r.n, 409, "POST", "/admin/v1/level", `{"bundle":"b2"}`, "bundle-snapshot")
			if got := desyncByName(t, r.n)["bmc"].Armed; len(got) != 1 {
				t.Errorf("after the refused move the BMC holds %+v armed, want its entry", got)
			}
		})
		t.Run("between levels whose rules differ the history of the old rule is dropped", func(t *testing.T) {
			r := modelServed(t, levelRig(t, "levels", desyncing(levelsL1, offDropped),
				desyncing(levelsL2, `{effect: power-on, outcome: dropped, pattern: {every: 1}}`)))
			forceOff(t, r)
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			if got, ok := desyncByName(t, r.n)["bmc"]; !ok || len(got.Armed)+len(got.Deferred) != 0 {
				t.Errorf("at b2 the BMC reports %+v, want its desync with nothing in force", got)
			}
			armOf(t, r.n, "bmc", "power-on")
		})
		t.Run("between levels with the same pattern rule its count of attempts is kept", func(t *testing.T) {
			second := `{effect: power-off, outcome: dropped, pattern: {every: 2}}`
			r := modelServed(t, levelRig(t, "levels", desyncing(levelsL1, second), desyncing(levelsL2, second)))
			forceOff(t, r)
			if got := r.Fetch(t, "POST", reset, `{"ResetType":"On"}`); got.Status/100 != 2 {
				t.Fatalf("On = %d %.200s", got.Status, got.Body)
			}
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			forceOff(t, r)
			if got := desyncByName(t, r.n)["bmc"]; got.Dropped != 1 {
				t.Errorf("after the second ForceOff, the first made before the move, the BMC reports %+v, want it dropped",
					got)
			}
		})
		const asked = `{effect: boot-order, outcome: dropped, reports: asked}`
		// believing has the BMC believe the host off, as a boot-order rule that reports what was asked left it.
		believing := func(t *testing.T, r *replay) {
			t.Helper()
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", withDesyncOf(t, snapshotOf(t, r.n), "bmc",
				`{"now":"2026-03-04T05:06:07Z","attempts":{},"dropped":0,"overflow":0,"armed":[],"deferred":[],`+
					`"overlay":[{"key":"host.power","text":"off","validity":"valid","gone":false,"entry":0,"cause":`+
					`{"id":0,"effect":"boot-order","outcome":"dropped","by":"pattern","at":"2026-03-04T05:06:07Z"}}],`+
					`"refused":[]}`))
		}
		believedOff := func(t *testing.T, r *replay) bool {
			t.Helper()
			return strings.Contains(string(r.Fetch(t, "GET", levelsHost).Body), `"PowerState":"Off"`)
		}
		t.Run("a value believed by a rule the new level lacks is dropped, the truth read again", func(t *testing.T) {
			r := modelServed(t, levelRig(t, "levels", desyncing(levelsL1, asked)))
			believing(t, r)
			if !believedOff(t, r) {
				t.Fatal("the BMC does not report the Off it believes")
			}
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			if believedOff(t, r) {
				t.Error("at a level without the rule the BMC still reports the Off it believed, want the truth")
			}
		})
		t.Run("between levels whose rules differ a value believed by the old rule is dropped", func(t *testing.T) {
			r := modelServed(t, levelRig(t, "levels", desyncing(levelsL1, asked),
				desyncing(levelsL2, `{effect: power-on, outcome: dropped}`)))
			believing(t, r)
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			if believedOff(t, r) {
				t.Error("at a level with other rules the BMC still reports the Off it believed, want the truth")
			}
		})
		t.Run("a value believed by a rule both levels have is kept", func(t *testing.T) {
			r := modelServed(t, levelRig(t, "levels", desyncing(levelsL1, asked), desyncing(levelsL2, asked)))
			believing(t, r)
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			if !believedOff(t, r) {
				t.Error("at a level with the same rule the BMC reports the truth, want the Off it believed")
			}
		})
	})
}

func TestLevelDarkDesync(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-332", func(t *testing.T) {
		const farState = `{"now":"2026-03-04T05:06:07Z","attempts":{},"dropped":2,"overflow":0,` +
			`"armed":[{"id":7,"effect":"boot-order","count":1,"after":0,"for":0,"added":"2026-03-04T05:06:07Z","applied":0}],` +
			`"deferred":[],"overlay":[],"refused":[]}`
		atB2 := func(t *testing.T) *replay {
			t.Helper()
			r := modelServed(t, levelRig(t, "pair"))
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", withDesyncOf(t, snapshotOf(t, r.n), "far", farState))
			return r
		}
		t.Run("a dark controller's entries are listed, and a clear by id reaches them", func(t *testing.T) {
			r := atB2(t)
			if got := desyncByName(t, r.n)["far"]; len(got.Armed) != 1 || got.Armed[0].ID != 7 || got.Dropped != 2 {
				t.Fatalf("status reports the dark far controller as %+v, want its entry 7 and its count", got)
			}
			adminWant(t, r.n, 409, "POST", "/admin/v1/level", `{"bundle":"b1"}`, "bundle-snapshot")
			adminWant(t, r.n, 204, "POST", "/admin/v1/desync/clear", `{"id":7}`)
			if got := desyncByName(t, r.n)["far"].Armed; len(got) != 0 {
				t.Errorf("after the clear the far controller holds %+v armed", got)
			}
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b1"}`)
		})
		t.Run("a clear of all reaches a dark controller's entries and its history", func(t *testing.T) {
			r := atB2(t)
			adminWant(t, r.n, 204, "POST", "/admin/v1/desync/clear", `{"all":true}`)
			if got, ok := desyncByName(t, r.n)["far"]; ok && (len(got.Armed) != 0 || got.Dropped != 0) {
				t.Errorf("after a clear of all the far controller reports %+v", got)
			}
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b1"}`)
		})
		t.Run("a dark controller that is replaced takes its entries with it", func(t *testing.T) {
			r := modelServed(t, levelRig(t, "pair", machines.Replace("platforms/pair/hardware.yaml",
				"  chassis: {kind: chassis}\n", "  chassis: {kind: chassis}\n  far: {kind: hmc}\n")))
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", withDesyncOf(t, snapshotOf(t, r.n), "far", farState))
			adminWant(t, r.n, 204, "POST", "/admin/v1/machine/remove", `{"component":"far"}`)
			adminWant(t, r.n, 204, "POST", "/admin/v1/machine/replace", `{"component":"far"}`)
			if got := desyncByName(t, r.n)["far"]; len(got.Armed) != 0 || got.Dropped != 0 {
				t.Errorf("the new far controller holds %+v, want nothing of the one it is in place of", got)
			}
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b1"}`)
		})
		t.Run("a dark controller's deferred effect comes back with a level that serves it, and lands at its event",
			func(t *testing.T) {
				r := modelServed(t, levelRig(t, "pair", machines.Replace("platforms/pair/controllers/far/L1.yaml",
					"capturedIn: bmc/L1\n", "capturedIn: bmc/L1\ncapabilities:\n"+
						"  desync: {effects: [{effect: power-on, outcome: deferred, until: ac-cycle}]}\n")))
				adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
				on := `{"now":"2026-03-04T05:06:07Z","attempts":{},"dropped":0,"overflow":0,"armed":[],` +
					`"deferred":[{"id":7,"effect":"power-on","until":"ac-cycle","at":"2026-03-04T05:06:07Z",` +
					`"act":{"power":{"computer":"host","op":"on"}},"targets":["host.power"]}],"overlay":[],"refused":[]}`
				adminWant(t, r.n, 204, "POST", "/admin/v1/restore", withDesyncOf(t, snapshotOf(t, r.n), "far", on))
				adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b1"}`)
				if got := desyncByName(t, r.n)["far"].Deferred; len(got) != 1 || got[0].ID != 7 {
					t.Fatalf("served again, the far controller holds %+v deferred, want its entry 7", got)
				}
				adminWant(t, r.n, 204, "POST", "/admin/v1/machine/ac-cycle", `{"computer":"host"}`)
				if got := desyncByName(t, r.n)["far"].Deferred; len(got) != 0 {
					t.Errorf("after the AC cycle the far controller still holds %+v deferred, want it landed", got)
				}
				r.clk.Advance(10 * bootOf(t, machines.Named(t, "pair"), "bmc")) // the BMC boots again after the cycle
				if got := r.Fetch(t, "GET", "/redfish/v1/Systems/1"); !strings.Contains(string(got.Body), `"PowerState":"On"`) {
					t.Errorf("after the AC cycle the host reads %d %.200s, want it on, the deferred power-on landed",
						got.Status, got.Body)
				}
			})
		t.Run("a restore takes desync history only where the level has desync: a snapshot with more is refused",
			func(t *testing.T) {
				r := modelServed(t, levelRig(t, "pair"))
				counted := `{"now":"2026-03-04T05:06:07Z","attempts":{},"dropped":2,"overflow":0,"armed":[],"deferred":[],` +
					`"overlay":[],"refused":[]}`
				code, _ := adminSend(t, r.n, "POST", "/admin/v1/restore", withDesyncOf(t, snapshotOf(t, r.n), "bmc", counted))
				if code/100 != 4 {
					t.Errorf("a restore with desync counts for a BMC that has no desync = %d, want it refused", code)
				}
			})
		t.Run("an entry held aside keeps its id from the ones armed after", func(t *testing.T) {
			r := modelServed(t, levelRig(t, "pair", machines.Replace("platforms/pair/controllers/bmc/L2.yaml",
				"capabilities:\n", "capabilities:\n  desync: {effects: [{effect: power-off, outcome: dropped}]}\n")))
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			snap := withDesyncOf(t, snapshotOf(t, r.n), "far", strings.Replace(farState, `"id":7`, `"id":1`, 1))
			adminWant(t, r.n, 204, "POST", "/admin/v1/restore", snap)
			if id := armOf(t, r.n, "bmc", "power-off"); id <= 1 {
				t.Errorf("an entry armed after the restore took id %d, want one past the far controller's 1", id)
			}
		})
	})
}

// stepsRigAt is the levels machine of the test roost modelled on bundle, whose tree states which bundle follows which.
func stepsRigAt(t *testing.T, bundle string) rig {
	t.Helper()
	m := machines.Named(t, "levels")
	cfg := modelledCfg(t, m, bundle)
	cfg.Level = admitted.LevelIn(t, m.Roost, admission.Request{Platform: m.Machine.Platform})
	cfg.Seed = []byte("steps")
	return cfg
}

func TestLevelSteps(t *testing.T) {
	t.Parallel()
	const l1, l2 = "IMG-ALPHA-STD-L1.bin", "IMG-ALPHA-STD-L2.bin"
	t.Run("T-MODEL-411", func(t *testing.T) {
		t.Run("a bundle the current one is not followed by is a conflict and the node stays", func(t *testing.T) {
			r := modelServed(t, stepsRigAt(t, "b1"))
			adminWant(t, r.n, 409, "POST", "/admin/v1/level", `{"bundle":"b3"}`, "bundle-not-followed")
			if got := imageOf(t, r); got != l1 {
				t.Errorf("after the refused act the image is %s, want %s", got, l1)
			}
			if f := r.n.Validity().Fixtures; len(f) == 0 || !strings.Contains(f[0].Level, "L1") {
				t.Errorf("after the refused act the fixtures are %+v, want the node at b1", f)
			}
		})
		t.Run("the refusal gives its reason alone, and a later act is judged from the same bundle", func(t *testing.T) {
			r := modelServed(t, stepsRigAt(t, "b1"))
			adminWant(t, r.n, 409, "POST", "/admin/v1/level", `{"bundle":"b3"}`, "bundle-not-followed")
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			if got := imageOf(t, r); got != l2 {
				t.Errorf("the image is %s, want %s", got, l2)
			}
		})
		t.Run("a bundle the current one is followed by is taken, and one it is not is refused from where the node is now",
			func(t *testing.T) {
				r := modelServed(t, stepsRigAt(t, "b1"))
				adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
				adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b3"}`)
				adminWant(t, r.n, 409, "POST", "/admin/v1/level", `{"bundle":"b1"}`, "bundle-not-followed")
				adminWant(t, r.n, 409, "POST", "/admin/v1/level", `{"bundle":"b2"}`, "bundle-not-followed")
			})
		t.Run("a bundle the tree lacks is still a bad request", func(t *testing.T) {
			r := modelServed(t, stepsRigAt(t, "b1"))
			adminWant(t, r.n, 400, "POST", "/admin/v1/level", `{"bundle":"no-such-bundle"}`, "no-bundle")
		})
	})
	t.Run("T-MODEL-412", func(t *testing.T) {
		t.Run("a node started on a bundle nothing follows is served, and a move to its own bundle is none", func(t *testing.T) {
			r := modelServed(t, stepsRigAt(t, "b3"))
			if got := imageOf(t, r); got != l2 {
				t.Fatalf("the image is %s, want %s", got, l2)
			}
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b3"}`)
			adminWant(t, r.n, 409, "POST", "/admin/v1/level", `{"bundle":"b1"}`, "bundle-not-followed")
		})
	})
	t.Run("T-MODEL-414", func(t *testing.T) {
		t.Run("a tree with no steps file lets a bundle follow any other", func(t *testing.T) {
			r := modelServed(t, levelRig(t, "pair"))
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b1"}`)
		})
	})
}

func TestLevel(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-320", func(t *testing.T) {
		t.Run("the operator's exposure of the node is kept across a level", func(t *testing.T) {
			cfg := levelsRig(t)
			cfg.AdminAddr = "0.0.0.0:0"
			r := modelServed(t, cfg)
			if !r.n.Validity().Exposure {
				t.Fatal("a node on every interface is not exposed")
			}
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			if !r.n.Validity().Exposure {
				t.Error("the node reads as not exposed after a level")
			}
		})
		t.Run("a node whose resolver is absent, or that serves one of several identities, has no such act", func(t *testing.T) {
			cfg := levelsRig(t)
			bare := cfg
			bare.Level = nil
			adminWant(t, modelServed(t, bare).n, 404, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			nodes, err := cfg.Bind(t, node.Replicas{Count: 2, Deployment: "d", Deployed: true}, clock.NewDriven(epoch))
			testkit.Must(t, err)
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() { done <- node.ServeAll(ctx, nodes) }()
			t.Cleanup(func() {
				cancel()
				nodetest.Within(t, done)
			})
			for _, n := range nodes {
				adminWant(t, n, 404, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
			}
			adminWant(t, servingOn(t, cfg, clock.NewDriven(epoch)), 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		})
		t.Run("a level races with no read of the node, and the next connection finds the new level", func(t *testing.T) {
			r := modelServed(t, levelsRig(t))
			var wg sync.WaitGroup
			stop := make(chan struct{})
			for _, read := range []func(){
				func() { _ = r.n.Validity() },
				func() { _ = r.n.BoundTo(levelsImage) },
				func() { _ = r.n.Resources() },
				func() { _ = r.n.Capture() },
				func() {
					adminSend(t, r.n, "POST", "/admin/v1/pins/clear", `{"controller":"bmc","path":"/x","pointer":"/A"}`)
				},
				func() { r.clk.Advance(time.Second) },
			} {
				wg.Go(func() {
					for {
						select {
						case <-stop:
							return
						default:
							read()
						}
					}
				})
			}
			l1, l2 := "IMG-ALPHA-STD-L1.bin", "IMG-ALPHA-STD-L2.bin"
			for _, to := range [][2]string{{"b2", l2}, {"b1", l1}, {"b2", l2}} {
				adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"`+to[0]+`"}`)
				if got := imageOf(t, r); got != to[1] {
					t.Errorf("after the act to %s a connection made reads %s, want %s", to[0], got, to[1])
				}
			}
			close(stop)
			nodetest.Joined(t, &wg)
		})
	})
}

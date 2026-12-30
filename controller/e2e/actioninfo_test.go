// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"encoding/json"
	"maps"
	"sync/atomic"
	"testing"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/capability"
	"github.com/sineferro/tyto/controller/update"
	"github.com/sineferro/tyto/machine"
)

// The systems whose reset advertises its values through an ActionInfo: the first there alone, the second there and inline
// too, the third through a link to an ActionInfo the capture does not hold.
const (
	sysInfo    = "/redfish/v1/Systems/4"
	sysBoth    = "/redfish/v1/Systems/5"
	sysLost    = "/redfish/v1/Systems/6"
	resetInfo  = sysInfo + "/ResetActionInfo"
	resetBoth  = sysBoth + "/ResetActionInfo"
	mgrInfo    = managerAt + "/ResetActionInfo"
	simpleInfo = updateService + "/SimpleUpdateActionInfo"
)

// actionInfo is an ActionInfo body listing the values of one parameter, and of one more that takes any.
func actionInfo(path, param string, values ...string) string {
	b, _ := json.Marshal(map[string]any{"@odata.id": path, "@odata.type": "#ActionInfo.v1_4_0.ActionInfo", "Id": "x",
		"Name": "Action Info", "Parameters": []map[string]any{{"Name": "Other", "DataType": "String"},
			{"Name": param, "DataType": "String", "Required": true, "AllowableValues": values}}})
	return string(b)
}

// resetWith is a reset action of target, with an inline list where inline is given and a link to info where it is.
func resetWith(action, target, info string, inline []string) string {
	m := map[string]any{"target": target}
	if inline != nil {
		m["ResetType@Redfish.AllowableValues"] = inline
	}
	if info != "" {
		m["@Redfish.ActionInfo"] = info
	}
	b, _ := json.Marshal(map[string]any{"#" + action: m})
	return string(b)
}

// informed is the write tree with the systems, manager and update service whose actions name ActionInfo resources.
func informed() captured {
	tree := tagged()
	system := func(path, info string, inline []string) controller.Resource {
		return allowing("GET, PATCH", `{"@odata.id":"`+path+`","Id":"x","PowerState":"On","Actions":`+
			resetWith("ComputerSystem.Reset", path+"/Actions/ComputerSystem.Reset", info, inline)+`}`)
	}
	tree[sysInfo] = system(sysInfo, resetInfo, nil)
	tree[resetInfo] = allowing("GET", actionInfo(resetInfo, "ResetType", "On", "ForceOff"))
	tree[sysBoth] = system(sysBoth, resetBoth, []string{"On", "GracefulShutdown"})
	tree[resetBoth] = allowing("GET", actionInfo(resetBoth, "ResetType", "On", "ForceRestart"))
	tree[sysLost] = system(sysLost, sysLost+"/ResetActionInfo", nil)
	tree[managerAt] = allowing("GET, PATCH", `{"@odata.id":"`+managerAt+`","Actions":`+
		resetWith("Manager.Reset", managerResetAt, mgrInfo, nil)+`}`)
	tree[mgrInfo] = allowing("GET", actionInfo(mgrInfo, "ResetType", "GracefulRestart"))
	tree[updateService] = allowing("GET", `{"@odata.id":"`+updateService+`","HttpPushUri":"`+pushURI+`",`+
		`"MultipartHttpPushUri":"`+multiURI+`","FirmwareInventory":{"@odata.id":"`+inventory+`"},`+
		`"Actions":{"#UpdateService.SimpleUpdate":{"target":"`+simpleURI+`","@Redfish.ActionInfo":"`+simpleInfo+`"}}}`)
	tree[simpleInfo] = allowing("GET", actionInfo(simpleInfo, "TransferProtocol", "HTTPS"))
	return tree
}

// informedComputers are the computers of the write tree's systems and of those informed adds.
func informedComputers() map[string]string {
	out := maps.Clone(computers)
	out[sysInfo], out[sysBoth], out[sysLost] = "host4", "host5", "host6"
	return out
}

// informedRig is a write rig over tree running the reset capability over it, and taking updates as u says where given.
func informedRig(t *testing.T, f family, tree captured, u *update.Config) *wrig {
	t.Helper()
	set, err := capability.New(capability.Context{ID: "bmc", Source: tree, Systems: informedComputers()},
		platform.Capabilities{Reset: &platform.Reset{}})
	if err != nil {
		t.Fatal(err)
	}
	w := writesWith(f.forms, nil)
	w.Resets, w.Systems, w.Update = set, informedComputers(), u
	return writeRigOn(t, f, tree, controller.WithWrites(w), managing(t, managerAt))
}

// acted is how many acts the machine was asked for on computer.
func (w *wrig) acted(computer string) int {
	n := 0
	for _, c := range w.m.Commands() {
		switch a := c.Act.(type) {
		case machine.Power:
			if a.Computer == computer {
				n++
			}
		case machine.Reset:
			if a.Target == computer {
				n++
			}
		}
	}
	return n
}

func TestActionInfo(t *testing.T) {
	t.Run("T-ACTION-001", func(t *testing.T) {
		f := families[0]
		t.Run("a system's reset takes the values its ActionInfo lists, and refuses others in the family's form",
			func(t *testing.T) {
				for _, c := range []struct {
					system, computer, rt string
					taken                bool
				}{
					{sysInfo, "host4", "ForceOff", true},
					{sysInfo, "host4", "On", true},
					{sysInfo, "host4", "GracefulShutdown", false},
					{sysBoth, "host5", "ForceRestart", true},
					{sysBoth, "host5", "GracefulShutdown", true},
					{sysBoth, "host5", "PowerCycle", false},
					{sysLost, "host6", "On", false},
				} {
					w := informedRig(t, f, informed(), nil)
					got := w.write("POST", c.system+"/Actions/ComputerSystem.Reset", `{"ResetType":"`+c.rt+`"}`)
					if !c.taken {
						w.wantRefusal(c.system+" "+c.rt, got, f.forms.NotInList, c.rt, "ResetType")
						if n := w.acted(c.computer); n != 0 {
							t.Errorf("%s %s refused, and the machine was asked for %d acts", c.system, c.rt, n)
						}
						continue
					}
					if got.Status != f.forms.Done.V.Status || w.acted(c.computer) != 1 {
						t.Errorf("%s %s = %d with %d acts, want it done with one", c.system, c.rt, got.Status,
							w.acted(c.computer))
					}
				}
			})
		t.Run("a manager's reset takes the restarts its ActionInfo lists, and refuses others", func(t *testing.T) {
			w := informedRig(t, f, informed(), nil)
			w.wantRefusal("a restart the ActionInfo does not list", w.write("POST", managerResetAt,
				`{"ResetType":"ForceRestart"}`), f.forms.NotInList, "ForceRestart", "ResetType")
			w.wantRefusal("a link that it does not take", w.write("POST", managerResetAt,
				`{"ResetType":"GracefulRestart","Target":{"@odata.id":"`+sys1+`"}}`), f.forms.Malformed)
			w = informedRig(t, f, informed(), nil)
			if got := w.write("POST", managerResetAt, `{"ResetType":"GracefulRestart"}`); got.Status != f.forms.Done.V.Status {
				t.Errorf("a restart the ActionInfo lists = %d, want the done form", got.Status)
			}
		})
		t.Run("a link to an ActionInfo not held, or listing no values, advertises nothing in its place", func(t *testing.T) {
			lost := func(tree captured, path, body string) captured {
				delete(tree, path)
				if body != "" {
					tree[path] = allowing("GET", body)
				}
				return tree
			}
			for _, c := range []struct {
				name string
				body string
			}{{"not held", ""}, {"no values", `{"Parameters":[{"Name":"ResetType"},{"Name":"TransferProtocol"}]}`}} {
				w := informedRig(t, f, lost(informed(), mgrInfo, c.body), nil)
				if got := w.write("POST", managerResetAt, `{"ResetType":"ForceRestart"}`); got.Status != f.forms.Done.V.Status {
					t.Errorf("%s: a manager restart = %d, want the restarts a manager takes where it advertises none",
						c.name, got.Status)
				}
				u := fetching(t, new(atomic.Int32))()
				w = informedRig(t, f, lost(informed(), simpleInfo, c.body), &u)
				srv := serve(t, false, plain(served(imgGood)))
				if got := w.simple(simpleBody(srv.uri("fw.bin"), "HTTP")); got.Status != 202 {
					t.Errorf("%s: a SimpleUpdate over a protocol the fetch reads = %d, want it taken", c.name, got.Status)
				}
			}
		})
		t.Run("an ActionInfo is served as captured", func(t *testing.T) {
			tree := informed()
			w := informedRig(t, f, tree, nil)
			for _, path := range []string{resetInfo, resetBoth, mgrInfo, simpleInfo} {
				got := w.do("GET", path, "", basicFor(admin))
				if got.Status != 200 || string(got.Body) != string(tree[path].Body) {
					t.Errorf("GET %s = %d %s, want the captured body", path, got.Status, got.Body)
				}
			}
		})
		t.Run("a SimpleUpdate takes the protocols its ActionInfo lists that the fetch reads", func(t *testing.T) {
			for _, c := range []struct {
				name   string
				inline []string
				proto  string
				taken  bool
			}{
				{"listed", nil, "HTTPS", true},
				{"not listed, though the fetch reads it", nil, "HTTP", false},
				{"listed inline alone", []string{"HTTP"}, "HTTP", true},
				{"listed by the ActionInfo beside an inline list", []string{"HTTP"}, "HTTPS", true},
				{"listed by neither", []string{"HTTP"}, "FTP", false},
			} {
				t.Run(c.name, func(t *testing.T) {
					tree := informed()
					if c.inline != nil {
						list, _ := json.Marshal(c.inline)
						tree[updateService] = allowing("GET", `{"@odata.id":"`+updateService+
							`","FirmwareInventory":{"@odata.id":"`+
							inventory+`"},"Actions":{"#UpdateService.SimpleUpdate":{"target":"`+simpleURI+
							`","@Redfish.ActionInfo":"`+simpleInfo+`","TransferProtocol@Redfish.AllowableValues":`+
							string(list)+`}}}`)
					}
					u := fetching(t, new(atomic.Int32))()
					w := informedRig(t, f, tree, &u)
					srv := serve(t, c.proto == "HTTPS", plain(served(imgGood)))
					got := w.simple(simpleBody(srv.uri("fw.bin"), c.proto))
					if !c.taken {
						w.wantRefusal(c.proto, got, f.forms.NotInList, c.proto, "TransferProtocol")
						if srv.hits.Load() != 0 {
							t.Errorf("%d fetches for a protocol refused, want none", srv.hits.Load())
						}
						return
					}
					if got.Status != 202 || srv.hits.Load() != 1 {
						t.Errorf("a SimpleUpdate over %s = %d with %d fetches, want it taken", c.proto, got.Status,
							srv.hits.Load())
					}
				})
			}
		})
	})
}

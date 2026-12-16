// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/platform/profile"
)

// The firmware inventory members a target may name: the gpu's and the board's, whose versions the controller shows, and
// one whose version it shows no slot of, as a part another controller flashes is.
const (
	invGPU   = "/redfish/v1/UpdateService/FirmwareInventory/GPU"
	invBoard = "/redfish/v1/UpdateService/FirmwareInventory/Board"
	invOther = "/redfish/v1/UpdateService/FirmwareInventory/Other"
)

// flashedInventory binds the version of each member the controller flashes to its part's active slot.
func flashedInventory() controller.Option {
	slots := map[string]machine.Key{invGPU: machine.Slot("gpu1", "firmware", machine.Active),
		invBoard: machine.Slot("board1", "firmware", machine.Active)}
	return controller.WithBinding(controller.Binding{At: func(path string) []controller.Bound {
		if k, ok := slots[path]; ok {
			return []controller.Bound{{Pointer: "/Version", Key: k, Kind: controller.Text}}
		}
		return nil
	}})
}

var notFlashed = controller.UpdateRefusal{Now: &profile.Refusal{Status: 400, Form: profile.Redfish,
	Message: "PropertyValueNotInList"}}

// targeting is the rig's update service, taking SimpleUpdates, honouring Targets in the not-flashed form where honour is set.
func targeting(t *testing.T, honour bool) controller.Update {
	t.Helper()
	u := fetching(t, new(atomic.Int32))()
	if honour {
		u.Refusals["not-flashed"] = notFlashed
		u.Targets = "not-flashed"
	}
	return u
}

// targetsJSON is targets as the JSON a client sends, none where targets is nil.
func targetsJSON(targets []string) string {
	b, _ := json.Marshal(targets)
	return string(b)
}

// sent is an update of the image that sets the gpu and the board, naming targets, as a multipart push or a SimpleUpdate
// from srv.
func sent(w *wrig, srv *site, fetch bool, targets []string) controller.Answer {
	params := map[string]any{}
	if targets != nil {
		params["Targets"] = targets
	}
	if fetch {
		params["ImageURI"] = srv.uri("two.bin")
		b, _ := json.Marshal(params)
		return w.simple(string(b))
	}
	b, _ := json.Marshal(params)
	body, ct := mpart(paramsPart(string(b)), filePart(imgTwo))
	return w.push(multiURI, body, ct)
}

// written are the slots the ledger's last run set, by component and firmware.
func written(t *testing.T, l *controller.Ledger) []string {
	t.Helper()
	rs := l.Report().Runs
	if len(rs) == 0 {
		t.Fatal("the ledger holds no run")
	}
	return slices.Sorted(maps.Keys(rs[len(rs)-1].Sets))
}

func TestUpdateTargets(t *testing.T) {
	t.Run("T-UPDATE-002", func(t *testing.T) {
		both := []string{"board1.firmware", "gpu1.firmware"}
		for _, fetch := range []bool{false, true} {
			name := map[bool]string{false: "push", true: "fetch"}[fetch]
			t.Run(name+": a set that honours Targets writes only the targets' slots", func(t *testing.T) {
				for _, c := range []struct {
					name    string
					targets []string
					want    []string
				}{
					{"one target", []string{invGPU}, []string{"gpu1.firmware"}},
					{"the other", []string{invBoard}, []string{"board1.firmware"}},
					{"both", []string{invBoard, invGPU}, both},
					{"none named", nil, both},
					{"an empty list", []string{}, both},
					{"an empty name, as no target", []string{""}, both},
				} {
					t.Run(c.name, func(t *testing.T) {
						cfg := targeting(t, true)
						w := updateRig(t, families[0], cfg, flashedInventory())
						srv := serve(t, true, plain(served(imgTwo)))
						if a := sent(w, srv, fetch, c.targets); a.Status != 202 {
							t.Fatalf("an update naming %v = %d %s, want 202", c.targets, a.Status, a.Body)
						}
						if got := written(t, cfg.Ledger); !slices.Equal(got, c.want) {
							t.Errorf("an update naming %v set %v, want %v", c.targets, got, c.want)
						}
					})
				}
			})
			t.Run(name+": a target the controller does not flash is refused in the set's form, and nothing is set",
				func(t *testing.T) {
					for _, targets := range [][]string{{invOther}, {invGPU, invOther}, {"/redfish/v1/Managers/1"}} {
						cfg := targeting(t, true)
						w := updateRig(t, families[0], cfg, flashedInventory())
						srv := serve(t, true, plain(served(imgTwo)))
						a := sent(w, srv, fetch, targets)
						if a.Status != 400 || !strings.Contains(string(a.Body), "PropertyValueNotInList") {
							t.Errorf("an update naming %v = %d %s, want the set's not-flashed form", targets, a.Status, a.Body)
						}
						if rs := cfg.Ledger.Report().Runs; len(rs) != 1 || rs[0].State != controller.RunRefused ||
							len(rs[0].Sets) != 0 {
							t.Errorf("the ledger holds %+v, want one run refused that set nothing", rs)
						}
						if fetch && srv.hits.Load() != 0 {
							t.Errorf("%d fetches for an update refused for its targets, want none", srv.hits.Load())
						}
					}
				})
			t.Run(name+": a set that states nothing reads Targets under their bounds and ignores them", func(t *testing.T) {
				for _, targets := range [][]string{{invGPU}, {invOther}} {
					cfg := targeting(t, false)
					w := updateRig(t, families[0], cfg, flashedInventory())
					srv := serve(t, true, plain(served(imgTwo)))
					if a := sent(w, srv, fetch, targets); a.Status != 202 {
						t.Fatalf("an update naming %v = %d %s, want 202", targets, a.Status, a.Body)
					}
					if got := written(t, cfg.Ledger); !slices.Equal(got, both) {
						t.Errorf("an update naming %v set %v, want every slot the image sets", targets, got)
					}
				}
				cfg := targeting(t, false)
				w := updateRig(t, families[0], cfg, flashedInventory())
				srv := serve(t, true, plain(served(imgTwo)))
				many := slices.Repeat([]string{invGPU}, 17)
				if a := sent(w, srv, fetch, many); a.Status == 202 {
					t.Errorf("an update naming %d targets was taken, want it refused as malformed", len(many))
				}
			})
		}
		t.Run("a target the image sets no slot of is refused as an image that sets nothing", func(t *testing.T) {
			cfg := targeting(t, true)
			w := updateRig(t, families[0], cfg, flashedInventory())
			body, ct := mpart(paramsPart(`{"Targets":["`+invBoard+`"]}`), filePart(imgGood))
			if a := w.push(multiURI, body, ct); a.Status == 202 {
				t.Errorf("an image that sets only the gpu, naming the board, was taken")
			}
			if rs := cfg.Ledger.Report().Runs; len(rs) != 1 || rs[0].State != controller.RunRefused ||
				rs[0].By != controller.ByImage || len(rs[0].Sets) != 0 {
				t.Errorf("the ledger holds %+v, want one run refused by its image that set nothing", rs)
			}
		})
		t.Run("a plain push names no target, and writes every slot the image sets", func(t *testing.T) {
			cfg := targeting(t, true)
			w := updateRig(t, families[0], cfg, flashedInventory())
			if a := w.push(pushURI, imgTwo); a.Status != 202 {
				t.Fatalf("a push = %d, want 202", a.Status)
			}
			if got := written(t, cfg.Ledger); !slices.Equal(got, both) {
				t.Errorf("a push set %v, want %v", got, both)
			}
		})
	})
}

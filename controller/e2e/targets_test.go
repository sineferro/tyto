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

	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/update"
)

// The firmware inventory members a target may name: the gpu's and the board's, whose versions the controller shows, and
// one that shows no slot that it flashes, but a choice of the gpu's.
const (
	invGPU   = "/redfish/v1/UpdateService/FirmwareInventory/GPU"
	invBoard = "/redfish/v1/UpdateService/FirmwareInventory/Board"
	invOther = "/redfish/v1/UpdateService/FirmwareInventory/Other"
)

// flashedInventory binds the version of each member the controller flashes to its part's active slot, beside a choice of the
// gpu's that every member shows.
func flashedInventory() controller.Option {
	slots := map[string]statekey.Key{invGPU: statekey.Slot("gpu1", "firmware", statekey.Active),
		invBoard: statekey.Slot("board1", "firmware", statekey.Active)}
	mode := controller.BoundProperty{Pointer: "/Mode", Key: statekey.Slot("gpu1", "mode", statekey.Active), Kind: controller.Text}
	return controller.WithBinding(controller.Binding{At: func(path string) []controller.BoundProperty {
		if k, ok := slots[path]; ok {
			return []controller.BoundProperty{mode, {Pointer: "/Version", Key: k, Kind: controller.Text}}
		}
		if path == invOther {
			return []controller.BoundProperty{mode}
		}
		return nil
	}})
}

var notFlashed = update.Refusal{Now: &profile.Refusal{Status: 400, Form: profile.Redfish,
	Message: "PropertyValueNotInList"}}

// targeting is the rig's update service, taking SimpleUpdates, honouring Targets in the not-flashed form where honour is set.
func targeting(t *testing.T, honour bool) update.Config {
	t.Helper()
	u := fetching(t, new(atomic.Int32))()
	if honour {
		u.Refusals["not-flashed"] = notFlashed
		u.Targets = "not-flashed"
		u.Flashes = func(s update.Slot) bool { return s.Firmware == "firmware" }
	}
	return u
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
func written(t *testing.T, l *update.Ledger) []string {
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
					{"one without its leading slash", []string{invGPU[1:]}, []string{"gpu1.firmware"}},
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
						if rs := cfg.Ledger.Report().Runs; len(rs) != 1 || rs[0].State != update.RunRefused ||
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
		t.Run("a target that stands for several is every one of them, and for none that its resource shows", func(t *testing.T) {
			gpu := update.Slot{Component: "gpu1", Firmware: "firmware"}
			board := update.Slot{Component: "board1", Firmware: "firmware"}
			more := update.Slot{Component: "x", Firmware: "y"}
			for name, c := range map[string]struct {
				stands  map[string][]update.Slot
				targets []string
				want    []string
			}{
				"two":                    {map[string][]update.Slot{invOther: {gpu, board}}, []string{invOther}, both},
				"one of what it sets":    {map[string][]update.Slot{invOther: {board, more}}, []string{invOther[1:]}, both[:1]},
				"one that it shows not":  {map[string][]update.Slot{invGPU: {board}}, []string{invGPU}, both[:1]},
				"beside a target of one": {map[string][]update.Slot{invOther: {gpu}}, []string{invOther, invBoard}, both},
			} {
				cfg := targeting(t, true)
				cfg.Stands = c.stands
				w := updateRig(t, families[0], cfg, flashedInventory())
				if a := sent(w, nil, false, c.targets); a.Status != 202 {
					t.Fatalf("%s: an update naming %v = %d %s, want 202", name, c.targets, a.Status, a.Body)
				}
				if got := written(t, cfg.Ledger); !slices.Equal(got, c.want) {
					t.Errorf("%s: an update naming %v set %v, want %v", name, c.targets, got, c.want)
				}
			}
		})
		t.Run("a target the image sets no slot of is refused as an image that sets nothing", func(t *testing.T) {
			cfg := targeting(t, true)
			w := updateRig(t, families[0], cfg, flashedInventory())
			body, ct := mpart(paramsPart(`{"Targets":["`+invBoard+`"]}`), filePart(imgGood))
			if a := w.push(multiURI, body, ct); a.Status == 202 {
				t.Errorf("an image that sets only the gpu, naming the board, was taken")
			}
			if rs := cfg.Ledger.Report().Runs; len(rs) != 1 || rs[0].State != update.RunRefused ||
				rs[0].By != update.ByImage || len(rs[0].Sets) != 0 {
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

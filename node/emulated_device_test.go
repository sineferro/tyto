// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"testing"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/emulated/endpoint"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node/board"
)

func deviceRig(t *testing.T, rule string) (*replay, endpoint.Part) {
	t.Helper()
	r := modelServed(t, levelRig(t, "stepped", machines.Replace("platforms/stepped/hardware.yaml",
		"bios.fw: {realisedBy: host-reset}", "bios.fw: "+rule)))
	return r, board.Device(r.n.board(answerer.BMC), answerer.BMC, platform.RecipeI2C{Of: "bios", Firmware: "fw"})
}

// stillWanted is the answer of a device that has not had to give its update up.
func stillWanted() bool { return true }

func TestEmulatedFirmwareDevice(t *testing.T) {
	t.Parallel()
	t.Run("a node's firmware device", func(t *testing.T) {
		t.Run("a flash takes the rule's time, then waits for its reset", func(t *testing.T) {
			r, d := deviceRig(t, "{realisedBy: host-reset, applyFor: 30s}")
			if got := d.State(); got != (endpoint.State{Active: "3.0", Methods: 1 << 3}) {
				t.Fatalf("State = %+v", got)
			}
			if !d.Flash("3.1", stillWanted) {
				t.Fatal("refused")
			}
			if got := d.State(); !got.Applying || got.Pending != "" {
				t.Errorf("while applying: %+v", got)
			}
			if d.Flash("3.1", stillWanted) {
				t.Error("a second flash of a part that is applying was taken")
			}
			r.clk.Advance(30 * time.Second)
			r.n.Machine().View()
			if got := d.State(); got.Applying || got.Pending != "3.1" || got.Active != "3.0" || got.FellBack {
				t.Errorf("landed: %+v", got)
			}
		})
		t.Run("a flash given up meanwhile writes nothing", func(t *testing.T) {
			_, d := deviceRig(t, "{realisedBy: none}")
			if d.Flash("3.1", func() bool { return false }) || d.State().Active != "3.0" {
				t.Errorf("State = %+v", d.State())
			}
		})
		t.Run("a rule of no reset makes it active at once", func(t *testing.T) {
			_, d := deviceRig(t, "{realisedBy: none}")
			if !d.Flash("3.1", stillWanted) {
				t.Fatal("refused")
			}
			if got := d.State(); got != (endpoint.State{Active: "3.1", Methods: 1 << 0}) {
				t.Errorf("State = %+v", got)
			}
		})
		for _, row := range []struct {
			class   string
			methods uint16
		}{{"controller-reset", 1 << 2}, {"dc-cycle", 1 << 4}, {"ac-cycle", 1 << 5}} {
			t.Run("the method of "+row.class, func(t *testing.T) {
				_, d := deviceRig(t, "{realisedBy: "+row.class+"}")
				if got := d.State().Methods; got != row.methods {
					t.Errorf("Methods = %#x", got)
				}
			})
		}
		for _, row := range []struct {
			name, interrupted string
			want              endpoint.State
		}{
			{"fallback", "fallback", endpoint.State{Active: "3.0", Methods: 1 << 3, FellBack: true}},
		} {
			t.Run("an AC cut during the apply leaves "+row.name, func(t *testing.T) {
				r, d := deviceRig(t, "{realisedBy: host-reset, applyFor: 30s, interrupted: "+row.interrupted+"}")
				if !d.Flash("3.1", stillWanted) {
					t.Fatal("refused")
				}
				if res := r.n.Machine().Do(machine.Command{From: machine.Source{Kind: machine.Operator},
					Act: machine.Feed{Feed: "feed-a"}}); res.Outcome != machine.Applied {
					t.Fatalf("the cut: %+v", res)
				}
				if got := d.State(); got != row.want {
					t.Errorf("State = %+v, want %+v", got, row.want)
				}
			})
		}
		t.Run("a part left dark is gone", func(t *testing.T) {
			r := replaceable(t)
			d := board.Device(r.n.board(answerer.BMC), answerer.BMC, platform.RecipeI2C{Of: "bmc", Firmware: "image"})
			if d.State().Gone {
				t.Fatal("gone before the cut")
			}
			bmcBricked(t, r)
			if !d.State().Gone {
				t.Error("a dark part is not gone")
			}
		})
		t.Run("a flash is the device's controller's, which must flash the part", func(t *testing.T) {
			r, _ := deviceRig(t, "{realisedBy: host-reset}")
			d := board.Device(r.n.board("hmc"), "hmc", platform.RecipeI2C{Of: "bios", Firmware: "fw"})
			if d.Flash("3.1", stillWanted) {
				t.Error("a flash from a controller that does not flash the part was taken")
			}
		})
		t.Run("the firmware steps say which versions are taken", func(t *testing.T) {
			_, d := deviceRig(t, "{realisedBy: host-reset}")
			if !d.Allowed("3.1") || d.Allowed("3.2") {
				t.Errorf("from 3.0: 3.1 %v, 3.2 %v", d.Allowed("3.1"), d.Allowed("3.2"))
			}
		})
	})
}

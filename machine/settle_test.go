// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/tyto/machine"
)

func settleCfg() machine.Config {
	return machine.Config{SKU: "rig", Hardware: rigHardware(), History: 1 << 12,
		State: map[machine.Key]machine.Value{gpuActive: valid("1.0"), bioActive: valid("1.0")},
		Hosts: none(machine.OSHonours), Delays: map[string]machine.Delays{"host": {On: 2 * time.Second, Off: 2 * time.Second}}}
}

var (
	acBack = cmd(operator, machine.Feed{Feed: "feed-a", On: true})
	boot   = cmd(operator, machine.Power{Computer: "host", Op: machine.On})
)

// regionsOf is the regions of want, as the settle holds them.
func regionsOf(want map[machine.Key]machine.Value, got map[machine.Key]machine.Value) map[machine.Key]machine.Value {
	out := map[machine.Key]machine.Value{}
	for k := range want {
		out[k] = got[k]
	}
	return out
}

func TestSettle(t *testing.T) {
	t.Run("T-MODEL-234", func(t *testing.T) {
		t.Run("a restored feed and a powered host settle the node as the machine runs it", func(t *testing.T) {
			got, _, err := machine.Settle(settleCfg(), []machine.Command{acBack, boot})
			want := powered()
			delete(want, gpuActive)
			delete(want, bioActive)
			if err != nil || !maps.Equal(regionsOf(want, got), want) {
				t.Errorf("Settle = %v, %v; want %v", got, err, want)
			}
		})
		t.Run("a restored feed alone settles the node on standby, the host off", func(t *testing.T) {
			got, _, err := machine.Settle(settleCfg(), []machine.Command{acBack})
			want := standby()
			delete(want, gpuActive)
			delete(want, bioActive)
			if err != nil || !maps.Equal(regionsOf(want, got), want) {
				t.Errorf("Settle = %v, %v; want %v", got, err, want)
			}
		})
		t.Run("with no act every region stays at its chart's start and none is touched", func(t *testing.T) {
			got, untouched, err := machine.Settle(settleCfg(), nil)
			want := dark()
			delete(want, gpuActive)
			delete(want, bioActive)
			if err != nil || !maps.Equal(regionsOf(want, got), want) {
				t.Errorf("Settle = %v, %v; want %v", got, err, want)
			}
			if !slices.Contains(untouched, nodePower) || !slices.Contains(untouched, hostBoot) {
				t.Errorf("untouched = %v, want every region", untouched)
			}
		})
		t.Run("a region an event moved is not untouched, and one none reached is", func(t *testing.T) {
			_, untouched, err := machine.Settle(settleCfg(), []machine.Command{acBack})
			if err != nil || slices.Contains(untouched, nodePower) || slices.Contains(untouched, pw("fan1")) ||
				!slices.Contains(untouched, hostBoot) || !slices.Contains(untouched, pw("gpu1")) {
				t.Errorf("untouched = %v, %v; want the host's boot progress and the gpu, not the node or the fan", untouched, err)
			}
		})
	})
	t.Run("T-MODEL-237", func(t *testing.T) {
		t.Run("it needs no clock of its own and settles the same twice", func(t *testing.T) {
			cfg := settleCfg()
			cfg.Clock = nil
			a, ua, errA := machine.Settle(cfg, []machine.Command{acBack, boot})
			b, ub, errB := machine.Settle(cfg, []machine.Command{acBack, boot})
			if errA != nil || errB != nil || len(a) == 0 || !maps.Equal(a, b) || !slices.Equal(ua, ub) {
				t.Errorf("Settle twice = %v, %v and %v, %v", a, errA, b, errB)
			}
		})
		t.Run("a machine that has not settled within the steps is an error", func(t *testing.T) {
			defer machine.SetSettleSteps(1)()
			if _, _, err := machine.Settle(settleCfg(), []machine.Command{acBack, boot}); !errors.Is(err, machine.ErrSettle) {
				t.Errorf("Settle = %v, want it unsettled", err)
			}
		})
		t.Run("an act the machine refuses is an error", func(t *testing.T) {
			if _, _, err := machine.Settle(settleCfg(), []machine.Command{boot}); !errors.Is(err, machine.ErrSettle) {
				t.Errorf("Settle = %v, want the power-on with no AC refused", err)
			}
		})
	})
}

func TestStart(t *testing.T) {
	t.Run("start state", func(t *testing.T) {
		t.Run("a captured host that is on starts on and booted, a captured one that is off starts off", func(t *testing.T) {
			for _, c := range []struct {
				name  string
				power string
				want  map[machine.Key]machine.Value
			}{{"on", machine.PowerOn, powered()}, {"off", machine.PowerOff, standby()}} {
				cfg := settleCfg()
				cfg.State[hostPower] = valid(c.power)
				got, _, err := machine.Start(cfg, "host")
				delete(c.want, gpuActive)
				delete(c.want, bioActive)
				if err != nil || !maps.Equal(regionsOf(c.want, got), c.want) {
					t.Errorf("%s: Start = %v, %v; want %v", c.name, got, err, c.want)
				}
			}
		})
		t.Run("a host captured off whose boot progress still reads running starts off, its progress as captured",
			func(t *testing.T) {
				// A BMC leaves the last boot's progress in place when the host goes off.
				cfg := settleCfg()
				cfg.State[hostPower] = valid(machine.PowerOff)
				cfg.State[hostBoot] = valid("OSRunning")
				got, _, err := machine.Start(cfg, "host")
				if err != nil || got[hostPower].Text != machine.PowerOff || got[hostBoot].Text != "OSRunning" {
					t.Errorf("Start = %v, %v; want the host off and its progress as captured", got, err)
				}
			})
		t.Run("a host captured off keeps only its boot progress: a part captured off that settles on is refused",
			func(t *testing.T) {
				cfg := settleCfg()
				cfg.State[hostPower] = valid(machine.PowerOff)
				cfg.State[machine.Region("fan1", machine.PowerRegion)] = valid(machine.PowerOff)
				if _, _, err := machine.Start(cfg, "host"); !errors.Is(err, machine.ErrMidBoot) {
					t.Errorf("Start = %v, want the fan captured off refused", err)
				}
			})
		t.Run("a region captured at another value than the machine settles at is refused", func(t *testing.T) {
			cfg := settleCfg()
			cfg.State[hostPower] = valid(machine.PowerOn)
			cfg.State[hostBoot] = valid("MemoryInitializationStarted")
			if _, _, err := machine.Start(cfg, "host"); !errors.Is(err, machine.ErrMidBoot) {
				t.Errorf("Start = %v, want the captured POST state refused", err)
			}
		})
	})
	t.Run("a config with no hardware is refused, not read", func(t *testing.T) {
		cfg := settleCfg()
		cfg.Hardware = nil
		if _, _, err := machine.Start(cfg, "host"); !errors.Is(err, machine.ErrConfig) {
			t.Errorf("Start = %v, want ErrConfig", err)
		}
	})
	t.Run("unset regions", func(t *testing.T) {
		t.Run("the regions it lists are those neither the settle moved nor the state bound", func(t *testing.T) {
			cfg := settleCfg()
			cfg.State[hostPower] = valid(machine.PowerOff)
			_, unset, err := machine.Start(cfg, "host")
			if err != nil || slices.Contains(unset, hostPower) || slices.Contains(unset, nodePower) ||
				!slices.Contains(unset, hostBoot) || !slices.Contains(unset, pw("gpu1")) {
				t.Errorf("Start unset = %v, %v; want the boot progress and the gpu, not the host or the node", unset, err)
			}
		})
	})
}

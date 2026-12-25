// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

func settleCfg() machine.Config {
	return machine.Config{SKU: "rig", Hardware: rigHardware(), History: 1 << 12,
		State: map[statekey.Key]machine.Value{gpuActive: valid("1.0"), bioActive: valid("1.0")},
		Hosts: none(machine.OSHonours), Delays: map[string]machine.Delays{"host": {On: 2 * time.Second, Off: 2 * time.Second}}}
}

var (
	acBack = cmd(operator, machine.Feed{Feed: "feed-a", On: true})
	boot   = cmd(operator, machine.Power{Computer: "host", Op: machine.On})
)

// regionsOf is the regions of want, as the settle holds them.
func regionsOf(want map[statekey.Key]machine.Value, got map[statekey.Key]machine.Value) map[statekey.Key]machine.Value {
	out := map[statekey.Key]machine.Value{}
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
				want  map[statekey.Key]machine.Value
			}{{"on", statekey.PowerOn, powered()}, {"off", statekey.PowerOff, standby()}} {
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
				cfg.State[hostPower] = valid(statekey.PowerOff)
				cfg.State[hostBoot] = valid("OSRunning")
				got, _, err := machine.Start(cfg, "host")
				if err != nil || got[hostPower].Text != statekey.PowerOff || got[hostBoot].Text != "OSRunning" {
					t.Errorf("Start = %v, %v; want the host off and its progress as captured", got, err)
				}
			})
		t.Run("a host captured off keeps only its boot progress: a part captured off that settles on is refused",
			func(t *testing.T) {
				cfg := settleCfg()
				cfg.State[hostPower] = valid(statekey.PowerOff)
				cfg.State[statekey.Region("fan1", statekey.PowerRegion)] = valid(statekey.PowerOff)
				if _, _, err := machine.Start(cfg, "host"); !errors.Is(err, machine.ErrMidBoot) {
					t.Errorf("Start = %v, want the fan captured off refused", err)
				}
			})
		t.Run("a region captured at another value than the machine settles at is refused", func(t *testing.T) {
			cfg := settleCfg()
			cfg.State[hostPower] = valid(statekey.PowerOn)
			cfg.State[hostBoot] = valid("MemoryInitializationStarted")
			if _, _, err := machine.Start(cfg, "host"); !errors.Is(err, machine.ErrMidBoot) {
				t.Errorf("Start = %v, want the captured POST state refused", err)
			}
		})
	})
	t.Run("a captured host that is on starts so where a signal lets it, and not where one does not", func(t *testing.T) {
		for guard, want := range map[string]error{"mirror(q:psu1.rating) == 3000": nil,
			"mirror(q:psu1.rating) != 3000": machine.ErrSettle} {
			o := guarding(rigOpts{hw: sigHardware()}, "power-on", guard)
			cfg := machine.Config{SKU: "sig", Hardware: o.hw, History: 1,
				State: map[statekey.Key]machine.Value{hostPower: valid(statekey.PowerOn)}}
			got, _, err := machine.Start(cfg, "host")
			if !errors.Is(err, want) || err == nil && got[hostPower] != valid(statekey.PowerOn) {
				t.Errorf("%s: Start = %v, %v; want %v", guard, got[hostPower], err, want)
			}
		}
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
			cfg.State[hostPower] = valid(statekey.PowerOff)
			_, unset, err := machine.Start(cfg, "host")
			if err != nil || slices.Contains(unset, hostPower) || slices.Contains(unset, nodePower) ||
				!slices.Contains(unset, hostBoot) || !slices.Contains(unset, pw("gpu1")) {
				t.Errorf("Start unset = %v, %v; want the boot progress and the gpu, not the host or the node", unset, err)
			}
		})
	})
}

// wantSettled requires the machine to say whether it has come to rest.
func wantSettled(t testing.TB, m *machine.Core, want bool, why string) {
	t.Helper()
	if got, _ := m.Settled(); got != want {
		t.Errorf("settled is %v, want %v %s", got, want, why)
	}
}

// A machine is settled once no transition is scheduled and no backed computer that is on is still booting.
func TestSettled(t *testing.T) {
	t.Run("a machine comes to rest", func(t *testing.T) {
		t.Run("a machine with nothing in hand is settled", func(t *testing.T) {
			m, _, _ := backed(t, nil)
			wantSettled(t, m, true, "of a machine at rest")
		})
		t.Run("a scheduled transition makes it unsettled, and the end of it settles it", func(t *testing.T) {
			onFor := map[string]machine.Delays{"host": {On: time.Second}}
			m, clk := driven(t, rigOpts{state: standby(), delays: onFor, hosts: none(machine.OSHonours)})
			applied(t, m, hostOn)
			wantSettled(t, m, false, "with the power-on delay pending")
			clk.Advance(time.Second)
			wantSettled(t, m, false, "with the POST of a host the timers run still walking")
			clk.Advance(time.Hour - time.Second)
			wantSettled(t, m, true, "after the power-on and the POST ended")
		})
		t.Run("a graceful shutdown the OS takes its time over is a scheduled transition too", func(t *testing.T) {
			m, clk := driven(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
			applied(t, m, hostOn)
			clk.Advance(time.Hour)
			wantSettled(t, m, true, "of a host that booted")
			applied(t, m, shutdown)
			wantSettled(t, m, false, "with the OS's answer due")
			clk.Advance(shutdownFor)
			wantSettled(t, m, true, "once the OS has turned the host off")
		})
		t.Run("a backed host is unsettled until its guest hands over, and settled at boot complete", func(t *testing.T) {
			m, clk, _ := backed(t, nil)
			applied(t, m, hostOn)
			wantSettled(t, m, false, "as the host powers on")
			clk.Advance(time.Hour)
			wantSettled(t, m, false, "with the POST walked and the guest's firmware not yet handed over")
			applied(t, m, found)
			wantSettled(t, m, true, "at the handover")
		})
		t.Run("a backed host with its boot progress short of its end is unsettled whatever is scheduled", func(t *testing.T) {
			m, clk, _ := backed(t, nil)
			applied(t, m, hang(cpuInit), hostOn)
			clk.Advance(time.Hour)
			wantBoot(t, m, cpuInit, "of a POST that hangs")
			wantSettled(t, m, false, "with the progress short of its end and nothing to take it there")
			applied(t, m, hostOff)
			wantSettled(t, m, true, "once the host is off")
		})
		t.Run("a backed host that found nothing to boot is settled at the no-boot state", func(t *testing.T) {
			m, clk, _ := backed(t, nil)
			applied(t, m, hostOn)
			clk.Advance(time.Hour)
			applied(t, m, nowhere)
			wantBoot(t, m, noBoot, "of a boot that found nothing")
			wantSettled(t, m, true, "at the host's no-boot state")
		})
		t.Run("the channel closes at the machine's next change", func(t *testing.T) {
			m, _, _ := backed(t, nil)
			_, changed := m.Settled()
			if changed == nil {
				t.Fatal("no channel to wait on")
			}
			select {
			case <-changed:
				t.Fatal("the channel was closed before anything changed")
			default:
			}
			applied(t, m, hostOn)
			select {
			case <-changed:
			default:
				t.Fatal("the channel stayed open through a change")
			}
		})
		t.Run("the channel closes when the machine leaves its rest with nothing shown", func(t *testing.T) {
			m, clk := driven(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
			applied(t, m, hostOn)
			clk.Advance(time.Hour)
			seq := m.View().Seq()
			_, changed := m.Settled()
			applied(t, m, shutdown)
			if m.View().Seq() != seq {
				t.Fatal("the shutdown showed a change, which this case is not about")
			}
			select {
			case <-changed:
			default:
				t.Fatal("the channel stayed open as the machine left its rest")
			}
			wantSettled(t, m, false, "with the OS's answer due")
		})
	})
}

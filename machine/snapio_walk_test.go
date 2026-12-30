// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

// Whatever acts brought a machine to a state, a machine like it takes the state back.
func TestEveryStateRestores(t *testing.T) {
	t.Parallel()
	opts := func() rigOpts {
		st := standby()
		st[statekey.Serial("gpu1")] = valid("S1")
		return rigOpts{state: st, hosts: none(machine.OSDelays), delays: map[string]machine.Delays{"host": {
			On: 2 * time.Second, Off: 3 * time.Second, Resets: map[machine.ResetClass]time.Duration{
				machine.HostReset: 2 * time.Second, machine.DCCycle: 4 * time.Second}}}}
	}
	for seed := range uint64(150) {
		r := rand.New(rand.NewPCG(seed, 0))
		m, clk := driven(t, opts())
		var walked []string
		for range 25 {
			c := anyAct(r)
			res := m.Do(c)
			d := time.Duration(r.IntN(5)) * time.Second
			clk.Advance(d)
			walked = append(walked, fmt.Sprintf("%s %T%+v: %s, then %s", c.From.Kind, c.Act, c.Act, res.Outcome, d))
			if err := build(t, opts()).Restore(bytes.NewReader(saved(t, m))); err != nil {
				t.Fatalf("seed %d: %v, after\n%q", seed, err, walked)
			}
		}
	}
}

// anyAct is an act on the rig's host or one of its parts, by whoever may make it.
func anyAct(r *rand.Rand) machine.Command {
	either := func() bool { return r.IntN(2) == 0 }
	fault := func(target, name, arg string) machine.Command {
		clears := either()
		if clears {
			arg = ""
		}
		return cmd(operator, machine.Fault{Target: target, Name: name, Arg: arg, Clear: clears})
	}
	from := pick(r, bmc, operator)
	flashed, part := pick(r, "gpu1", "bios"), pick(r, "gpu1", "nic1", "pex1", "bios", "psu1", "fan1")
	version := fmt.Sprint(2 + r.IntN(3))
	switch r.IntN(14) {
	case 0, 1:
		return cmd(from, machine.Power{Computer: "host", Op: pick(r, machine.On, machine.Off, machine.Button,
			machine.ButtonHold, machine.Shutdown, machine.Restart)})
	case 2:
		return cmd(from, machine.Reset{Target: "host", Class: pick(r, machine.HostReset, machine.DCCycle, machine.ACCycle)})
	case 3:
		return cmd(operator, machine.Feed{Feed: "feed-a", On: r.IntN(3) > 0})
	case 4:
		return flash(bmc, flashed, version, time.Duration(r.IntN(3))*5*time.Second)
	case 5:
		return cmd(from, machine.WriteSlot{Component: flashed, Firmware: "fw", Slot: pick(r, statekey.Active, statekey.Pending),
			Version: version})
	case 6:
		return ownReset(bmc, "bmc")
	case 7:
		return fault(part, statekey.FaultAbsent, "")
	case 8:
		return cmd(operator, machine.Reseat{Component: part})
	case 9:
		return cmd(operator, machine.Replace{Component: "gpu1", Serial: "S" + version})
	case 10:
		return fault("host", statekey.FaultPostHang, pick(r, cpuInit, memInit))
	case 11:
		return fault("host", pick(r, statekey.FaultNoBoot, statekey.FaultUnconsumed), "")
	case 12:
		return cmd(from, machine.Stage{Computer: "host", Settings: map[string]string{"QuietBoot": version}, Now: either()})
	}
	return cmd(from, machine.Boot{Computer: "host", Target: pick(r, "", "Pxe"), Continuous: either()})
}

func pick[T any](r *rand.Rand, from ...T) T { return from[r.IntN(len(from))] }

// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"strings"
	"testing"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

func TestReseat(t *testing.T) {
	reseat := cmd(operator, machine.Reseat{Component: "gpu1"})
	t.Run("a reseat puts back a part that was off the bus and realises what its loss of power realises", func(t *testing.T) {
		m := build(t, rigOpts{})
		mustDo(t, m, gpu1Gone, machine.Applied)
		mustDo(t, m, cmd(operator, machine.WriteSlot{Component: "gpu1", Firmware: "fw", Slot: statekey.Pending,
			Version: "2.0"}), machine.Applied)
		seq := m.View().Seq()
		mustDo(t, m, reseat, machine.Applied)
		wantBatches(t, since(t, m, seq), batch(reseat, epoch, machine.Change{Key: gpuAbsent, Gone: true},
			set(gpuActive, "2.0"), machine.Change{Key: gpuStaged, Gone: true}))
	})
	t.Run("a reseat of a part seated and with nothing pending changes nothing", func(t *testing.T) {
		m := build(t, rigOpts{})
		mustDo(t, m, reseat, machine.Applied)
		nothingPublished(t, m, 0, "a moot reseat")
	})
	t.Run("a reseat of no part is invalid, and only the operator reseats", func(t *testing.T) {
		m := build(t, rigOpts{})
		refusedAll(t, m, machine.Invalid, cmd(operator, machine.Reseat{Component: "gpu9"}),
			cmd(operator, machine.Reseat{}))
		refusedAll(t, m, machine.Unreachable, cmd(bmc, machine.Reseat{Component: "gpu1"}),
			cmd(machine.Source{Kind: machine.Computer, ID: "host"}, machine.Reseat{Component: "gpu1"}))
	})
}

func TestReplace(t *testing.T) {
	replace := func(serial string) machine.Command {
		return cmd(operator, machine.Replace{Component: "gpu1", Serial: serial})
	}
	gpuNew := statekey.Region("gpu1", statekey.Renewed)
	// serialed is the powered rig with the GPU's serial bound: a part whose serial the machine holds.
	serialed := func() rigOpts {
		s := powered()
		s[gpuSerial] = valid("SN-0000")
		return rigOpts{state: s}
	}
	t.Run("a replace gives the part its new serial and changes nothing else", func(t *testing.T) {
		m := build(t, serialed())
		applied(t, m, replace("SN-0001"), replace("SN-0002"))
		wantBatches(t, allBatches(t, m), batch(replace("SN-0001"), epoch, set(gpuSerial, "SN-0001"), set(gpuNew, "")),
			batch(replace("SN-0002"), epoch, set(gpuSerial, "SN-0002")))
	})
	t.Run("a replace puts back a part that was off the bus, as a reseat does", func(t *testing.T) {
		m := build(t, serialed())
		mustDo(t, m, gpu1Gone, machine.Applied)
		seq := m.View().Seq()
		mustDo(t, m, replace("SN-0003"), machine.Applied)
		wantBatches(t, since(t, m, seq), batch(replace("SN-0003"), epoch, machine.Change{Key: gpuAbsent, Gone: true},
			set(gpuSerial, "SN-0003"), set(gpuNew, "")))
	})
	t.Run("the new serial survives a snapshot", func(t *testing.T) {
		m := build(t, serialed())
		mustDo(t, m, replace("SN-0004"), machine.Applied)
		again := build(t, serialed())
		mustRestore(t, again, saved(t, m))
		if v := read(again.View(), gpuSerial); v[gpuSerial] != valid("SN-0004") {
			t.Errorf("restored serial %+v, want SN-0004", v)
		}
	})
	t.Run("a replace of no part, of one whose serial nothing binds, or with no serial is invalid, and only the "+
		"operator replaces", func(t *testing.T) {
		m := build(t, serialed())
		refusedAll(t, m, machine.Invalid, cmd(operator, machine.Replace{Component: "gpu9", Serial: "SN-1"}),
			cmd(operator, machine.Replace{Component: "bios", Serial: "SN-1"}),
			replace(""), replace(strings.Repeat("9", 5<<10)), replace("\xff"))
		refusedAll(t, m, machine.Unreachable, cmd(bmc, machine.Replace{Component: "gpu1", Serial: "SN-1"}))
	})
}

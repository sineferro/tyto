// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"maps"
	"testing"
	"time"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

var (
	portA = statekey.Unplugged("host", "eth0")
	portB = statekey.Unplugged("host", "NIC.Slot.1")
)

func pull(computer, port string, out bool) machine.Command {
	return cmd(operator, machine.Cable{Computer: computer, Port: port, Out: out})
}

// A cable out is state held until it is put back, one key to a port.
func TestCable(t *testing.T) {
	t.Run("pulled and put back, a port at a time", func(t *testing.T) {
		m := build(t, rigOpts{})
		applied(t, m, pull("host", "eth0", true), pull("host", "NIC.Slot.1", true))
		both := map[statekey.Key]machine.Value{portA: valid(""), portB: valid("")}
		if got := read(m.View(), portA, portB); !maps.Equal(got, both) {
			t.Errorf("cables %+v, want both out", got)
		}
		mustDo(t, m, pull("host", "eth0", false), machine.Applied)
		if got := read(m.View(), portA, portB); !maps.Equal(got, map[statekey.Key]machine.Value{portB: valid("")}) {
			t.Errorf("after a put back %+v, want only the second out", got)
		}
	})
	t.Run("the history says the operator pulled it and put it back", func(t *testing.T) {
		m := build(t, rigOpts{})
		out, in := pull("host", "eth0", true), pull("host", "eth0", false)
		applied(t, m, out, in)
		wantBatches(t, allBatches(t, m), batch(out, epoch, set(portA, "")),
			batch(in, epoch, machine.Change{Key: portA, Gone: true}))
	})
	t.Run("a pull of a cable that is out, and a put back of one that is in, change nothing", func(t *testing.T) {
		m := build(t, rigOpts{})
		mustDo(t, m, pull("host", "eth0", false), machine.Applied)
		nothingPublished(t, m, 0, "a put back of a cable that is in")
		applied(t, m, pull("host", "eth0", true))
		seq := m.View().Seq()
		mustDo(t, m, pull("host", "eth0", true), machine.Applied)
		nothingPublished(t, m, seq, "a second pull")
	})
	t.Run("a computer that is not one, or no port, is refused", func(t *testing.T) {
		m := build(t, rigOpts{})
		mustDo(t, m, pull("nobody", "eth0", true), machine.Invalid)
		mustDo(t, m, pull("gpu1", "eth0", true), machine.Invalid)
		mustDo(t, m, pull("host", "", true), machine.Invalid)
		nothingPublished(t, m, 0, "a refused pull")
	})
	t.Run("only the operator pulls a cable", func(t *testing.T) {
		m := build(t, rigOpts{})
		mustDo(t, m, cmd(bmc, machine.Cable{Computer: "host", Port: "eth0", Out: true}), machine.Unreachable)
		mustDo(t, m, cmd(armBMC, machine.Cable{Computer: "host", Port: "eth0", Out: true}), machine.Unreachable)
		mustDo(t, m, cmd(sched, machine.Cable{Computer: "host", Port: "eth0", Out: true}), machine.Invalid)
		mustDo(t, m, cmd(machine.Source{Kind: machine.Computer, ID: "host"},
			machine.Cable{Computer: "host", Port: "eth0", Out: true}), machine.Unreachable)
		nothingPublished(t, m, 0, "a pull that was refused")
	})
	t.Run("a computer holds no more cables out than the bound", func(t *testing.T) {
		m := build(t, rigOpts{})
		defer machine.SetCables(2)()
		applied(t, m, pull("host", "a", true), pull("host", "b", true))
		mustDo(t, m, pull("host", "c", true), machine.Invalid)
		mustDo(t, m, pull("host", "a", true), machine.Applied)
		mustDo(t, m, pull("host", "a", false), machine.Applied)
		mustDo(t, m, pull("host", "c", true), machine.Applied)
	})
	t.Run("it holds through a power-off, every reset and the loss of AC", func(t *testing.T) {
		m, clk := driven(t, rigOpts{delays: map[string]machine.Delays{"host": {Off: time.Second}}})
		applied(t, m, pull("host", "eth0", true))
		out := func(when string) {
			t.Helper()
			if got := read(m.View(), portA); !maps.Equal(got, map[statekey.Key]machine.Value{portA: valid("")}) {
				t.Errorf("%s: cable %+v, want it out", when, got)
			}
		}
		for _, step := range []struct {
			name string
			cs   []machine.Command
		}{
			{"a power-off", []machine.Command{hostOff}},
			{"a host reset", []machine.Command{hostOn, cmd(bmc, machine.Reset{Target: "host", Class: machine.HostReset})}},
			{"a DC cycle", []machine.Command{cmd(bmc, machine.Reset{Target: "host", Class: machine.DCCycle})}},
			{"an AC cycle", []machine.Command{cmd(operator, machine.Reset{Target: "host", Class: machine.ACCycle})}},
			{"the loss of AC", []machine.Command{feedOff}},
			{"its return", []machine.Command{acBack}},
		} {
			applied(t, m, step.cs...)
			clk.Advance(time.Hour)
			out(step.name)
		}
	})
	t.Run("a snapshot holds it, and a restore puts it back", func(t *testing.T) {
		m := build(t, rigOpts{})
		applied(t, m, pull("host", "eth0", true))
		blob := saved(t, m)
		applied(t, m, pull("host", "eth0", false), pull("host", "NIC.Slot.1", true))
		mustRestore(t, m, blob)
		if got := read(m.View(), portA, portB); !maps.Equal(got, map[statekey.Key]machine.Value{portA: valid("")}) {
			t.Errorf("restored %+v, want the first port out and the second in", got)
		}
	})
	t.Run("a snapshot with a cable out of a part, with text, or past the bound is refused", func(t *testing.T) {
		m := build(t, rigOpts{})
		applied(t, m, pull("host", "eth0", true))
		blob := saved(t, m)
		tryRestore(t, blob)
		for name, data := range map[string][]byte{
			"a cable of no computer": mutate(t, blob, func(v map[string]any) {
				stateOf(v)[statekey.Unplugged("gpu1", "eth0").String()] = map[string]any{"text": "", "validity": "valid"}
			}),
			"a cable with text": withText(t, blob, portA, "x"),
			"a cable of no port": mutate(t, blob, func(v map[string]any) {
				stateOf(v)[statekey.Unplugged("host", "").String()] = map[string]any{"text": "", "validity": "valid"}
			}),
		} {
			t.Run(name, func(t *testing.T) { tryRestore(t, data, machine.ErrSnapshot) })
		}
		defer machine.SetCables(1)()
		tryRestore(t, blob)
		tryRestore(t, mutate(t, blob, func(v map[string]any) {
			stateOf(v)[portB.String()] = map[string]any{"text": "", "validity": "valid"}
		}), machine.ErrSnapshot)
	})
}

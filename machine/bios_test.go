// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"bytes"
	"errors"
	"maps"
	"reflect"
	"testing"
	"time"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/backend"
	"github.com/sineferro/tyto/machine/machinetest"
)

// asker is a BIOS that tells the test each ask it is given.
type asker struct{ asks chan uint64 }

func (a asker) Ask(computer string, ask uint64) {
	if computer == "host" {
		a.asks <- ask
	}
}

func withBIOS(t *testing.T) (*machine.Core, *clock.Driven, asker) {
	t.Helper()
	m, clk := driven(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
	a := asker{make(chan uint64, 8)}
	if err := m.AttachBIOS("host", a); err != nil {
		t.Fatal(err)
	}
	return m, clk, a
}

func (a asker) next(t *testing.T) uint64 {
	t.Helper()
	select {
	case n := <-a.asks:
		return n
	case <-time.After(10 * time.Second):
		t.Fatal("the BIOS was never asked")
	}
	return 0
}

func answer(ask uint64, b machine.Boot) machine.Command {
	b.Computer, b.Ask = "host", ask
	return cmd(bmc, b)
}

func TestBIOSHold(t *testing.T) {
	t.Run("the start waits for the answer, and the request is the host's from there", func(t *testing.T) {
		m, clk, a := withBIOS(t)
		mustDo(t, m, hostOn, machine.Applied)
		ask := a.next(t)
		clk.Advance(machine.BIOSWait - time.Second)
		v := read(m.View(), hostPower, hostBoot)
		if v[hostPower] != valid(statekey.PowerOn) || v[hostBoot] != valid(statekey.BootNone) {
			t.Fatalf("a host that waits for its BIOS shows %+v", v)
		}
		mustDo(t, m, answer(ask, machine.Boot{Target: "Pxe", Mode: "UEFI"}), machine.Applied)
		got := read(m.View(), hostBoot, bootTarget, bootEnabled)
		if got[hostBoot] != valid(cpuInit) || got[bootTarget] != valid("Pxe") || got[bootEnabled] != valid(statekey.Once) {
			t.Errorf("after the answer %+v", got)
		}
		clk.Advance(time.Hour)
		if v := read(m.View(), hostBoot, bootTarget); v[hostBoot] != valid(complete) || v[bootTarget].Text != "" {
			t.Errorf("a one-time request is not taken at boot complete: %+v", v)
		}
	})
	t.Run("a host held from a start that kept its last boot's progress shows none, not boot complete", func(t *testing.T) {
		state := standby()
		state[hostBoot] = valid(complete)
		m, _ := driven(t, rigOpts{state: state, hosts: none(machine.OSHonours)})
		if err := m.AttachBIOS("host", asker{make(chan uint64, 8)}); err != nil {
			t.Fatal(err)
		}
		mustDo(t, m, hostOn, machine.Applied)
		if v := read(m.View(), hostBoot); v[hostBoot] != valid(statekey.BootNone) ||
			machine.BootComplete(m.View(), "host", complete) {
			t.Errorf("a host held for its BIOS shows %+v, boot complete %v", v, machine.BootComplete(m.View(), "host", complete))
		}
	})
	t.Run("an answer that holds no request leaves none, whatever came before", func(t *testing.T) {
		m, _, a := withBIOS(t)
		mustDo(t, m, bootReq("Hdd", "", true), machine.Applied)
		mustDo(t, m, hostOn, machine.Applied)
		mustDo(t, m, answer(a.next(t), machine.Boot{}), machine.Applied)
		if v := read(m.View(), bootTarget, bootEnabled); v[bootTarget].Text != "" || v[bootEnabled].Text != "" {
			t.Errorf("a request of an earlier start stands: %+v", v)
		}
	})
	t.Run("the end of the wait starts the host with none", func(t *testing.T) {
		m, clk, a := withBIOS(t)
		mustDo(t, m, bootReq("Hdd", "", true), machine.Applied)
		mustDo(t, m, hostOn, machine.Applied)
		ask := a.next(t)
		clk.Advance(machine.BIOSWait)
		if v := read(m.View(), hostBoot, bootTarget, bootEnabled); v[hostBoot] != valid(cpuInit) || v[bootTarget].Text != "" ||
			v[bootEnabled].Text != "" {
			t.Errorf("at the end of the wait %+v", v)
		}
		refusedBy(t, m, answer(ask, machine.Boot{Target: "Pxe"}), "stale-ask")
		if v := read(m.View(), bootTarget); v[bootTarget].Text != "" {
			t.Errorf("a late answer was taken: %+v", v)
		}
	})
	t.Run("an answer that is stale or not a controller's is refused", func(t *testing.T) {
		m, clk, a := withBIOS(t)
		mustDo(t, m, hostOn, machine.Applied)
		ask := a.next(t)
		refusedBy(t, m, answer(ask+1, machine.Boot{Target: "Pxe"}), "stale-ask")
		mustDo(t, m, cmd(machine.Source{Kind: machine.Operator}, machine.Boot{Computer: "host", Target: "Pxe", Ask: ask}),
			machine.Invalid)
		mustDo(t, m, answer(ask, machine.Boot{}), machine.Applied)
		refusedBy(t, m, answer(ask, machine.Boot{}), "stale-ask")
		mustDo(t, m, hostOff, machine.Applied)
		clk.Advance(time.Hour)
		mustDo(t, m, hostOn, machine.Applied)
		next := a.next(t)
		if next == ask {
			t.Fatalf("a second start has the ask %d of the first", next)
		}
		refusedBy(t, m, answer(ask, machine.Boot{Target: "Pxe"}), "stale-ask")
	})
	t.Run("a power-off ends the wait, and a host reset leaves it", func(t *testing.T) {
		m, clk, a := withBIOS(t)
		mustDo(t, m, hostOn, machine.Applied)
		ask := a.next(t)
		mustDo(t, m, hostCycle(bmc, machine.HostReset), machine.Applied)
		clk.Advance(machine.BIOSWait - time.Second)
		if v := read(m.View(), hostBoot); v[hostBoot] != valid(statekey.BootNone) {
			t.Fatalf("a reset started the host that waits: %+v", v)
		}
		mustDo(t, m, answer(ask, machine.Boot{}), machine.Applied)
		mustDo(t, m, hostOff, machine.Applied)
		mustDo(t, m, hostOn, machine.Applied)
		ask = a.next(t)
		mustDo(t, m, hostOff, machine.Applied)
		clk.Advance(time.Hour)
		refusedBy(t, m, answer(ask, machine.Boot{}), "stale-ask")
	})
	t.Run("a reset of a host that started holds the start again, for an ask of its own", func(t *testing.T) {
		m, clk, a := withBIOS(t)
		mustDo(t, m, hostOn, machine.Applied)
		first := a.next(t)
		mustDo(t, m, answer(first, machine.Boot{}), machine.Applied)
		clk.Advance(time.Hour)
		mustDo(t, m, hostCycle(bmc, machine.HostReset), machine.Applied)
		ask := a.next(t)
		clk.Advance(machine.BIOSWait - time.Second)
		if v := read(m.View(), hostBoot); v[hostBoot] != valid(statekey.BootNone) {
			t.Fatalf("a reset started the host before its BIOS answered: %+v", v)
		}
		refusedBy(t, m, answer(first, machine.Boot{Target: "Pxe"}), "stale-ask")
		mustDo(t, m, answer(ask, machine.Boot{Target: "Pxe", Mode: "UEFI"}), machine.Applied)
		if v := read(m.View(), hostBoot, bootTarget); v[hostBoot] != valid(cpuInit) || v[bootTarget] != valid("Pxe") {
			t.Errorf("after the answer to the reset's ask %+v", v)
		}
	})
	t.Run("the end of the wait is the BIOS's boot with none, not a second power-on", func(t *testing.T) {
		m, clk, a := withBIOS(t)
		mustDo(t, m, hostOn, machine.Applied)
		a.next(t)
		seq := m.View().Seq()
		clk.Advance(machine.BIOSWait)
		got := since(t, m, seq)
		want := cmd(machine.Source{Kind: machine.Computer, ID: "host"}, machine.Boot{Computer: "host"})
		if len(got) != 1 || !reflect.DeepEqual(got[0].Cause, want) || !got[0].At.Equal(epoch.Add(machine.BIOSWait)) {
			t.Errorf("the end of the wait is published as %+v", got)
		}
	})
	t.Run("a computer with none starts at once", func(t *testing.T) {
		m, _ := driven(t, rigOpts{state: standby(), hosts: none(machine.OSHonours)})
		mustDo(t, m, hostOn, machine.Applied)
		if v := read(m.View(), hostBoot); v[hostBoot] != valid(cpuInit) {
			t.Errorf("a host with no BIOS shows %+v", v)
		}
	})
	t.Run("the host's VM is launched when the hold ends, and not before", func(t *testing.T) {
		m, clk, a := withBIOS(t)
		b := machinetest.NewBackend()
		attachTo(t, m, "host", b)
		mustDo(t, m, bootReq("Hdd", "", true), machine.Applied)
		mustDo(t, m, hostOn, machine.Applied)
		ask := a.next(t)
		clk.Advance(machine.BIOSWait - time.Second)
		wantOrders(t, b)
		mustDo(t, m, answer(ask, machine.Boot{Target: "Pxe", Mode: "UEFI"}), machine.Applied)
		wantOrders(t, b, backend.Order{Op: backend.Start, Start: 1, Boot: backend.Boot{Target: "Pxe"}})
	})
	t.Run("a reset of the VM that runs waits for the BIOS, and the VM is reset with the answer", func(t *testing.T) {
		m, clk, a := withBIOS(t)
		b := machinetest.NewBackend()
		attachTo(t, m, "host", b)
		mustDo(t, m, hostOn, machine.Applied)
		mustDo(t, m, answer(a.next(t), machine.Boot{}), machine.Applied)
		mustDo(t, m, hostCycle(bmc, machine.HostReset), machine.Applied)
		ask := a.next(t)
		clk.Advance(machine.BIOSWait - time.Second)
		mustDo(t, m, answer(ask, machine.Boot{Target: "Pxe", Mode: "UEFI"}), machine.Applied)
		wantOrders(t, b, anOrder(backend.Start, 1),
			backend.Order{Op: backend.Reset, Start: 1, Resets: 1, Boot: backend.Boot{Target: "Pxe"}})
	})
	t.Run("the VM is launched at the end of the wait with none", func(t *testing.T) {
		m, clk, a := withBIOS(t)
		b := machinetest.NewBackend()
		attachTo(t, m, "host", b)
		mustDo(t, m, hostOn, machine.Applied)
		a.next(t)
		clk.Advance(machine.BIOSWait - time.Second)
		wantOrders(t, b)
		clk.Advance(time.Second)
		wantOrders(t, b, anOrder(backend.Start, 1))
	})
	t.Run("a guest's own reset in a reset's hold is the hold's: no POST starts, and the VM is reset once", func(t *testing.T) {
		m, clk, a, b := backedBIOS(t, machine.Boot{})
		mustDo(t, m, hostCycle(bmc, machine.HostReset), machine.Applied)
		ask := a.next(t)
		mustDo(t, m, resetItself(1), machine.Applied)
		clk.Advance(machine.BIOSWait - time.Second)
		if v := read(m.View(), hostBoot); v[hostBoot] != valid(statekey.BootNone) {
			t.Fatalf("the guest's reset started the host that waits: %+v", v)
		}
		mustDo(t, m, answer(ask, machine.Boot{Target: "Pxe", Mode: "UEFI"}), machine.Applied)
		wantOff(t, m, clk, b, anOrder(backend.Start, 1), pxeReset)
	})
	t.Run("a guest's own reboot waits for the BIOS, and the VM is reset with the answer", func(t *testing.T) {
		m, clk, a, b := backedBIOS(t, machine.Boot{})
		mustDo(t, m, resetItself(1), machine.Applied)
		ask := a.next(t)
		refusedBy(t, m, handed(1), "boot-settled")
		clk.Advance(machine.BIOSWait - time.Second)
		if v := read(m.View(), hostBoot); v[hostBoot] != valid(statekey.BootNone) {
			t.Fatalf("the reboot started the host before its BIOS answered: %+v", v)
		}
		mustDo(t, m, answer(ask, machine.Boot{Target: "Pxe", Mode: "UEFI"}), machine.Applied)
		if v := read(m.View(), hostBoot, bootTarget); v[hostBoot] != valid(cpuInit) || v[bootTarget] != valid("Pxe") {
			t.Errorf("after the answer to the reboot's ask %+v", v)
		}
		wantOff(t, m, clk, b, anOrder(backend.Start, 1), pxeReset)
	})
	t.Run("a guest's own reboot unanswered starts the host once, at the end of the wait, with no request", func(t *testing.T) {
		m, clk, a, b := backedBIOS(t, machine.Boot{Target: "Hdd", Continuous: true})
		mustDo(t, m, resetItself(1), machine.Applied)
		ask := a.next(t)
		clk.Advance(machine.BIOSWait)
		if v := read(m.View(), hostBoot); v[hostBoot] != valid(cpuInit) {
			t.Fatalf("at the end of the wait %+v", v)
		}
		refusedBy(t, m, answer(ask, machine.Boot{Target: "Pxe"}), "stale-ask")
		hdd := backend.Order{Op: backend.Start, Start: 1, Boot: backend.Boot{Target: "Hdd"}}
		wantOff(t, m, clk, b, hdd, resetOrder(backend.Reset, 1, 1))
	})
}

// backedBIOS is withBIOS with a backend that runs the host, which is on and booted, its first hold answered with first.
func backedBIOS(t *testing.T, first machine.Boot) (*machine.Core, *clock.Driven, asker, *machinetest.Backend) {
	t.Helper()
	m, clk, a := withBIOS(t)
	b := machinetest.NewBackend()
	attachTo(t, m, "host", b)
	mustDo(t, m, hostOn, machine.Applied)
	mustDo(t, m, answer(a.next(t), first), machine.Applied)
	clk.Advance(time.Hour)
	return m, clk, a, b
}

// pxeReset is the reset of the host's first start that gives its boot the PXE request an answer holds.
var pxeReset = backend.Order{Op: backend.Reset, Start: 1, Resets: 1, Boot: backend.Boot{Target: "Pxe"}}

// wantOff turns the host off and fails unless its backend got start, then reset and nothing else before the kill.
func wantOff(t *testing.T, m *machine.Core, clk *clock.Driven, b *machinetest.Backend, start, reset backend.Order) {
	t.Helper()
	mustDo(t, m, hostOff, machine.Applied)
	clk.Advance(time.Hour)
	wantOrders(t, b, start, reset, resetOrder(backend.Kill, 1, 1))
}

// heldOpts is the rig of withBIOS on clk, for a machine that replaces one.
func heldOpts(clk clock.Clock) rigOpts {
	return rigOpts{state: standby(), hosts: none(machine.OSHonours), clk: clk}
}

func TestBIOSHoldMoves(t *testing.T) {
	const before = 4 * time.Second
	t.Run("a hold goes on in the machine that replaces it, which takes the answer to it", func(t *testing.T) {
		from, clk, a := withBIOS(t)
		mustDo(t, from, hostOn, machine.Applied)
		ask := a.next(t)
		clk.Advance(before)
		m := successor(t, from, heldOpts(clk))
		m.TakeBackends(from)
		v := read(m.View(), hostPower, hostBoot)
		if v[hostPower] != valid(statekey.PowerOn) || v[hostBoot] != valid(statekey.BootNone) {
			t.Fatalf("the host that waits shows %+v after the move", v)
		}
		mustDo(t, m, answer(ask, machine.Boot{Target: "Pxe"}), machine.Applied)
		if v := read(m.View(), hostBoot, bootTarget); v[hostBoot] != valid(cpuInit) || v[bootTarget] != valid("Pxe") {
			t.Errorf("after the answer %+v", v)
		}
	})
	t.Run("a hold ends at its own bound on the machine that replaces it", func(t *testing.T) {
		from, clk, a := withBIOS(t)
		mustDo(t, from, hostOn, machine.Applied)
		a.next(t)
		clk.Advance(before)
		m := successor(t, from, heldOpts(clk))
		m.TakeBackends(from)
		clk.Advance(machine.BIOSWait - before - time.Nanosecond)
		if v := read(m.View(), hostBoot); v[hostBoot] != valid(statekey.BootNone) {
			t.Fatalf("the host started before the bound: %+v", v)
		}
		clk.Advance(time.Nanosecond)
		if v := read(m.View(), hostBoot); v[hostBoot] != valid(cpuInit) {
			t.Errorf("at the bound %+v", v)
		}
	})
	t.Run("an answer of before the move is stale after it, and a start after it is numbered anew", func(t *testing.T) {
		from, clk, a := withBIOS(t)
		mustDo(t, from, hostOn, machine.Applied)
		first := a.next(t)
		mustDo(t, from, answer(first, machine.Boot{}), machine.Applied)
		mustDo(t, from, hostOff, machine.Applied)
		clk.Advance(time.Hour)
		mustDo(t, from, hostOn, machine.Applied)
		second := a.next(t)
		m := successor(t, from, heldOpts(clk))
		m.TakeBackends(from)
		refusedBy(t, m, answer(first, machine.Boot{Target: "Pxe"}), "stale-ask")
		mustDo(t, m, answer(second, machine.Boot{}), machine.Applied)
		mustDo(t, m, hostOff, machine.Applied)
		clk.Advance(time.Hour)
		mustDo(t, m, hostOn, machine.Applied)
		if third := a.next(t); third == first || third == second {
			t.Fatalf("the start after the move has the ask %d of one before it", third)
		}
		refusedBy(t, m, answer(second, machine.Boot{Target: "Pxe"}), "stale-ask")
	})
}

func TestBIOSHoldRestore(t *testing.T) {
	m, clk, a := withBIOS(t)
	mustDo(t, m, hostOn, machine.Applied)
	a.next(t)
	clk.Advance(3 * time.Second)
	blob := saved(t, m)
	restoreTo := func(t *testing.T, data []byte, hosts map[string]machine.Host) (*machine.Core, *clock.Driven, error) {
		t.Helper()
		into, at := driven(t, rigOpts{state: standby(), hosts: hosts})
		return into, at, into.Restore(bytes.NewReader(data))
	}
	restoreInto := func(t *testing.T, data []byte) (*machine.Core, *clock.Driven, error) {
		t.Helper()
		return restoreTo(t, data, none(machine.OSHonours))
	}
	t.Run("a saved hold restores, and ends at what was left of it", func(t *testing.T) {
		into, at, err := restoreInto(t, blob)
		if err != nil {
			t.Fatalf("Restore: %v", err)
		}
		at.Advance(machine.BIOSWait - 3*time.Second - time.Nanosecond)
		if v := read(into.View(), hostBoot); v[hostBoot] != valid(statekey.BootNone) {
			t.Fatalf("the restored hold ended early: %+v", v)
		}
		at.Advance(time.Nanosecond)
		if v := read(into.View(), hostBoot); v[hostBoot] != valid(cpuInit) {
			t.Errorf("at the end of the restored hold %+v", v)
		}
	})
	t.Run("a hold restored where a BIOS is attached is asked anew, and takes no answer of before", func(t *testing.T) {
		m, clk, a := withBIOS(t)
		mustDo(t, m, hostOn, machine.Applied)
		first := a.next(t)
		clk.Advance(3 * time.Second)
		if err := m.Restore(bytes.NewReader(blob)); err != nil {
			t.Fatalf("Restore: %v", err)
		}
		again := a.next(t)
		if again == first {
			t.Fatalf("the restored hold has the ask %d of the one before", first)
		}
		refusedBy(t, m, answer(first, machine.Boot{Target: "Pxe"}), "stale-ask")
		mustDo(t, m, answer(again, machine.Boot{Target: "Pxe"}), machine.Applied)
		if v := read(m.View(), hostBoot, bootTarget); v[hostBoot] != valid(cpuInit) || v[bootTarget] != valid("Pxe") {
			t.Errorf("after the answer %+v", v)
		}
	})
	hold := func(v map[string]any) map[string]any {
		for _, x := range v["scheduled"].([]any) {
			if d := x.(map[string]any); d["event"] == "bios-ask" {
				return d
			}
		}
		t.Fatal("the snapshot holds no hold")
		return nil
	}
	at := func(d time.Duration) string { return epoch.Add(3*time.Second + d).Format(time.RFC3339Nano) }
	for name, data := range map[string][]byte{
		"a hold longer than the wait": mutate(t, blob, func(v map[string]any) {
			hold(v)["due"] = at(machine.BIOSWait + time.Nanosecond)
		}),
		"two holds of one computer": mutate(t, blob, func(v map[string]any) {
			c := maps.Clone(hold(v))
			c["due"] = at(time.Second)
			v["scheduled"] = append(v["scheduled"].([]any), c)
		}),
		"a hold of a computer that is off": mutate(t, blob, func(v map[string]any) {
			entry(v, hostPower)["text"] = statekey.PowerOff
		}),
		"a hold of a host that has started": withText(t, blob, hostBoot, cpuInit),
		"a hold with a POST step": mutate(t, blob, func(v map[string]any) {
			v["scheduled"] = append(v["scheduled"].([]any), map[string]any{"target": "host", "due": at(time.Second),
				"event": "boot-progress"})
		}),
		"a hold with a graceful request": mutate(t, blob, func(v map[string]any) {
			v["scheduled"] = append(v["scheduled"].([]any), map[string]any{"target": "host", "due": at(time.Second),
				"event": "shutdown"})
		}),
		"a hold of a part": mutate(t, blob, func(v map[string]any) { hold(v)["target"] = "gpu1" }),
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, err := restoreInto(t, data); !errors.Is(err, machine.ErrSnapshot) {
				t.Errorf("Restore = %v, want ErrSnapshot", err)
			}
		})
	}
	t.Run("a hold with a graceful request, of a host that walks no POST", func(t *testing.T) {
		bare := map[string]machine.Host{"host": {OS: machine.OSHonours, Shutdown: shutdownFor}}
		if _, _, err := restoreTo(t, blob, bare); err != nil {
			t.Fatalf("the hold alone: Restore = %v", err)
		}
		asked := mutate(t, blob, func(v map[string]any) {
			v["scheduled"] = append(v["scheduled"].([]any), map[string]any{"target": "host", "due": at(time.Second),
				"event": "shutdown"})
		})
		if _, _, err := restoreTo(t, asked, bare); !errors.Is(err, machine.ErrSnapshot) {
			t.Errorf("Restore = %v, want ErrSnapshot", err)
		}
	})
}

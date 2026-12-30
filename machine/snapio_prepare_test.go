// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"bytes"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

// strayed is a restore rig whose state differs from its snapshot's.
func strayed(t testing.TB) (*machine.Core, []byte) {
	t.Helper()
	m, _, blob := restoreRig(t)
	mustDo(t, m, stageImage("gpu1", "9.9"), machine.Applied)
	return m, blob
}

func TestPrepareInstall(t *testing.T) {
	t.Run("Prepare changes nothing and publishes nothing, and the image holds what the snapshot holds", func(t *testing.T) {
		m, blob := strayed(t)
		before, seq := saved(t, m), m.View().Seq()
		img, err := m.Prepare(bytes.NewReader(blob))
		if err != nil || img == nil {
			t.Fatalf("Prepare = %v, %v", img, err)
		}
		if after := saved(t, m); !bytes.Equal(after, before) || m.View().Seq() != seq {
			t.Error("Prepare changed the machine")
		}
		if !img.Holds(gpuStaged) || img.Holds(statekey.Quantity("no.such")) {
			t.Errorf("the image holds the staged image %v and a quantity no snapshot names %v, want true and false",
				img.Holds(gpuStaged), img.Holds(statekey.Quantity("no.such")))
		}
		without := mutate(t, blob, func(v map[string]any) { delete(stateOf(v), gpuStaged.String()) })
		bare, err := m.Prepare(bytes.NewReader(without))
		if err != nil || bare.Holds(gpuStaged) {
			t.Errorf("a snapshot without the staged image: Prepare = %v, holds it %v", err, err == nil && bare.Holds(gpuStaged))
		}
	})
	t.Run("Prepare refuses what Restore refuses, with no image, and changes nothing", func(t *testing.T) {
		m, blob := strayed(t)
		before, seq := saved(t, m), m.View().Seq()
		bad := mutate(t, blob, func(v map[string]any) { v["sku"] = canary })
		img, err := m.Prepare(bytes.NewReader(bad))
		if img != nil || !errors.Is(err, machine.ErrPlatform) {
			t.Errorf("Prepare of another platform's snapshot = %v, %v, want no image and ErrPlatform", img, err)
		}
		if after := saved(t, m); !bytes.Equal(after, before) || m.View().Seq() != seq {
			t.Error("a refused Prepare changed the machine")
		}
	})
	t.Run("Install lands what Restore lands, as one batch", func(t *testing.T) {
		restored, blob := strayed(t)
		installed, _ := strayed(t)
		seq := installed.View().Seq()
		mustRestore(t, restored, blob)
		img, err := installed.Prepare(bytes.NewReader(blob))
		if err != nil {
			t.Fatal(err)
		}
		if err := installed.Install(img, nil); err != nil {
			t.Fatalf("Install = %v", err)
		}
		if got, want := saved(t, installed), saved(t, restored); !bytes.Equal(got, want) || !bytes.Equal(got, blob) {
			t.Errorf("Install left\n%s\nwhere Restore left\n%s", got, want)
		}
		if got, want := since(t, installed, seq), since(t, restored, seq); len(got) != 1 || !reflect.DeepEqual(got, want) {
			t.Errorf("Install published %+v, want Restore's %+v", got, want)
		}
	})
	t.Run("an installed image has each signal's validity taken again", func(t *testing.T) {
		m := build(t, rigOpts{hw: sigHardware(), state: sigOn()})
		stale := mutate(t, saved(t, m), func(v map[string]any) { entry(v, pw("gpu1"))["text"] = statekey.PowerOff })
		img, err := m.Prepare(bytes.NewReader(stale))
		if err != nil {
			t.Fatal(err)
		}
		if err := m.Install(img, nil); err != nil {
			t.Fatal(err)
		}
		if v, ok := m.View().Value(gpuTemp); !ok || v.Validity != machine.Unpowered || v.Text != "40" {
			t.Errorf("installed %+v %v, want the temperature kept and unpowered, as its part's state has it", v, ok)
		}
	})
	t.Run("a stopped machine installs nothing, and Restore looks at the machine before the body", func(t *testing.T) {
		m, blob := strayed(t)
		img, err := m.Prepare(bytes.NewReader(blob))
		if err != nil {
			t.Fatal(err)
		}
		seq := m.View().Seq()
		m.Stop()
		if err := m.Install(img, nil); !errors.Is(err, machine.ErrStopped) {
			t.Errorf("Install after Stop = %v, want the writer stopped", err)
		}
		wantValue(t, m, gpuStaged, "9.9", "the stopped machine unchanged")
		if m.View().Seq() != seq {
			t.Error("Install after Stop published")
		}
		if err := m.Restore(bytes.NewReader([]byte("not JSON"))); !errors.Is(err, machine.ErrStopped) {
			t.Errorf("Restore of a malformed body after Stop = %v, want the writer stopped", err)
		}
	})
	t.Run("Prepare reads the machine's graph while it ticks", func(t *testing.T) {
		clk := clock.NewDriven(epoch)
		m := build(t, rigOpts{hw: sigHardware(), state: sigOn(), clk: clk})
		blob := saved(t, m)
		var wg sync.WaitGroup
		wg.Go(func() {
			for range 50 {
				clk.Advance(time.Second)
			}
		})
		for range 50 {
			if _, err := m.Prepare(bytes.NewReader(blob)); err != nil {
				t.Errorf("Prepare of the machine's own save = %v", err)
				break
			}
		}
		wg.Wait()
	})
}

func TestOwnSavePrepares(t *testing.T) {
	prepares := func(t *testing.T, m *machine.Core) {
		t.Helper()
		if _, err := m.Prepare(bytes.NewReader(saved(t, m))); err != nil {
			t.Fatalf("Prepare of the machine's own save = %v", err)
		}
	}
	held := func(t *testing.T, o rigOpts) (*machine.Core, *clock.Driven, asker) {
		t.Helper()
		m, clk := driven(t, o)
		a := asker{make(chan uint64, 8)}
		if err := m.AttachBIOS("host", a); err != nil {
			t.Fatal(err)
		}
		return m, clk, a
	}
	t.Run("an OS set to ignore requests acts on the one in hand", func(t *testing.T) {
		m, clk := driven(t, rigOpts{hosts: none(machine.OSHonours)})
		applied(t, m, shutdown, cmd(operator, machine.OS{Computer: "host", Response: machine.OSIgnores}))
		prepares(t, m)
		clk.Advance(shutdownFor)
		wantValue(t, m, hostPower, statekey.PowerOff, "at the time of the request in hand")
	})
	t.Run("a hold from a start that kept its last boot's progress", func(t *testing.T) {
		state := standby()
		state[hostBoot] = valid(complete)
		m, _, _ := held(t, rigOpts{state: state, hosts: none(machine.OSHonours)})
		applied(t, m, hostOn)
		prepares(t, m)
	})
	t.Run("a graceful request to a host with no POST, held for its BIOS, is taken to no effect", func(t *testing.T) {
		bare := map[string]machine.Host{"host": {OS: machine.OSHonours, Shutdown: shutdownFor}}
		m, clk, _ := held(t, rigOpts{state: standby(), hosts: bare})
		applied(t, m, hostOn, shutdown)
		prepares(t, m)
		clk.Advance(shutdownFor)
		wantValue(t, m, hostPower, statekey.PowerOn, "after the time a request would take")
	})
	t.Run("a host reset that takes time ends a hold, and the POST after it holds anew", func(t *testing.T) {
		took := map[machine.ResetClass]time.Duration{machine.HostReset: time.Second}
		resets := map[string]machine.Delays{"host": {Resets: took}}
		m, clk, a := held(t, rigOpts{state: standby(), hosts: none(machine.OSHonours), delays: resets})
		applied(t, m, hostOn)
		first := a.next(t)
		applied(t, m, hostCycle(bmc, machine.HostReset))
		prepares(t, m)
		refusedBy(t, m, answer(first, machine.Boot{Target: "Pxe"}), "stale-ask")
		clk.Advance(time.Second)
		again := a.next(t)
		if again == first {
			t.Fatalf("the POST after the reset has the ask %d of the one before", first)
		}
		wantValue(t, m, hostBoot, statekey.BootNone, "in the hold after the reset")
		prepares(t, m)
		applied(t, m, answer(again, machine.Boot{Target: "Pxe", Mode: "UEFI"}))
		wantValue(t, m, hostBoot, cpuInit, "after the answer")
	})
}

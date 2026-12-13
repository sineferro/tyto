// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"bytes"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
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
		if !img.Holds(gpuStaged) || img.Holds(machine.Quantity("no.such")) {
			t.Errorf("the image holds the staged image %v and a quantity no snapshot names %v, want true and false",
				img.Holds(gpuStaged), img.Holds(machine.Quantity("no.such")))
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
		stale := mutate(t, saved(t, m), func(v map[string]any) { entry(v, pw("gpu1"))["text"] = machine.PowerOff })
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

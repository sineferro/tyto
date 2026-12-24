// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package author

import (
	"errors"
	"testing"

	"github.com/sineferro/tyto/author/authortest"
)

func TestMachineBounds(t *testing.T) {
	t.Run("T-ROOST-021", func(t *testing.T) {
		dir := authortest.Roost(t, "relay", "cap")
		calls := 0
		was := decodeBody
		t.Cleanup(func() { decodeBody = was })
		decodeBody = func(b []byte) (Map, bool) { calls++; return was(b) }
		scaffold := func(platform string) error {
			calls = 0
			_, err := Scaffold(t.Context(), Request{Roost: dir, Capture: "cap", Platform: platform, Machine: platform})
			return err
		}
		if err := scaffold("all"); err != nil {
			t.Fatal(err)
		}
		all := calls
		wasMax := maxMachineBytes
		t.Cleanup(func() { maxMachineBytes = wasMax })
		maxMachineBytes = 6000
		if err := scaffold("some"); !errors.Is(err, ErrBounds) {
			t.Fatalf("Scaffold = %v, want %v", err, ErrBounds)
		}
		if calls >= all/2 {
			t.Errorf("the machine file was built from %d of %d bodies before the bound refused it", calls, all)
		}
		maxMachineBytes = 5
		if err := scaffold("none"); !errors.Is(err, ErrBounds) || calls != 0 {
			t.Errorf("a body over the bound was decoded: Scaffold = %v after %d decodes", err, calls)
		}
		maxMachineBytes = wasMax
		write(t, dir, "machines/there.yaml", "kept\n")
		if err := scaffold("there"); !errors.Is(err, ErrExists) || calls != 0 {
			t.Errorf("a machine file that is there: Scaffold = %v after %d decodes, want %v before any", err, calls, ErrExists)
		}
	})
}

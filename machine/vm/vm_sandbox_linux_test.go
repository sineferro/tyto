// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"slices"
	"testing"

	"github.com/sineferro/tyto/machine/backend"
)

// Every launch of the program runs in its seccomp sandbox unless the settings turn it off.
func TestSandboxed(t *testing.T) {
	for _, off := range []bool{false, true} {
		r := newRig(t)
		s := r.settings()
		s.NoSandbox = off
		v, err := Open(s, r.config())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(v.Close)
		launched := []*fake{r.next()}
		for _, o := range []backend.Order{{Op: backend.Start, Start: 1},
			{Op: backend.Reset, Start: 1, Resets: 1, Boot: backend.Boot{Nothing: true}}} {
			v.Do(o)
			launched = append(launched, r.next())
		}
		for n, f := range launched {
			if slices.Contains(f.Args, "-sandbox") == off {
				t.Errorf("sandbox off %v: launch %d has args %q", off, n, f.Args)
			}
		}
	}
}

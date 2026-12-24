// SPDX-License-Identifier: BSD-3-Clause

package authortest

import (
	"bytes"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/roost/testing/machines"
)

// A machine the caller has changed in memory, whose file is as it was, is captured as changed.
func TestCaptureOfAMachineChangedInMemory(t *testing.T) {
	dir := Empty(t)
	m := *machines.Named(t, "plain")
	capture(t, dir, &m, "first", m.Machine.Family)
	held := *m.Machine
	held.Styles = maps.Clone(held.Styles)
	style := held.Styles["bmc"]
	style.Headers = append(slices.Clone(style.Headers), []string{"X-Held", "1"})
	held.Styles["bmc"], m.Machine = style, &held
	capture(t, dir, &m, "second", m.Machine.Family)
	for name, want := range map[string]bool{"first": false, "second": true} {
		data, err := os.ReadFile(filepath.Join(dir, roostdir.SanitizedDir, name, "requests.jsonl"))
		if err != nil || bytes.Contains(data, []byte("X-Held")) != want {
			t.Errorf("the capture %s shows the added header: %v (%v), want %v", name, !want, err, want)
		}
	}
}

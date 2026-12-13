// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"bytes"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/testing/hooks"
)

func init() {
	markerFirst = func(t *testing.T) {
		r := newRig(t, script(), nil)
		var once sync.Once
		took, marked, headerOnly := false, false, false
		hooks.OnRecordWrite(func(int) {
			once.Do(func() {
				took = true
				_, err := os.Lstat(filepath.Join(r.out, marker.Name))
				marked = err == nil
				data, err := os.ReadFile(filepath.Join(r.out, trace.File))
				headerOnly = err == nil && bytes.Count(data, []byte("\n")) == 1
			})
		})
		t.Cleanup(func() { hooks.OnRecordWrite(nil) })
		okExchange(t, r, get("/redfish/v1/", r.run.Addr()))
		r.finish()
		if !took || !marked || !headerOnly {
			t.Errorf("at the first line: taken %v, marker %v, header alone %v; want all", took, marked, headerOnly)
		}
	}
}

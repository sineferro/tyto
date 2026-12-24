// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package roost_test

import (
	"fmt"
	"reflect"
	"runtime"
	"sync/atomic"
	"testing"

	"github.com/sineferro/tyto/roost"
)

var readsOnce atomic.Int32

// A reading of a file another reading is parsing waits for that parse rather than parsing again, and is given a copy of
// its own.
func TestMachineReadOnce(t *testing.T) {
	// A file of its own each run, which no memo holds.
	data := fmt.Appendf(nil, "%s# read at once, run %d\n", root, readsOnce.Add(1))
	parses, waiting, release := roost.HoldParses(t)
	defer release()
	got := make(chan *roost.Oracle, 3)
	for range 3 {
		go func() {
			m, err := roost.ReadMachine(data)
			if err != nil {
				t.Error(err)
			}
			got <- m
		}()
	}
	for parses.Load() < 1 || waiting() < 2 {
		runtime.Gosched()
	}
	release()
	a, b, c := <-got, <-got, <-got
	if n := parses.Load(); n != 1 {
		t.Fatalf("three readings at once parsed %d times, want once", n)
	}
	if a == nil || b == nil || c == nil || !reflect.DeepEqual(a, b) || !reflect.DeepEqual(b, c) {
		t.Fatal("readings that waited got another machine than the parse's")
	}
	a.Resources[0].Path = "/redfish/v1/changed"
	if b.Resources[0].Path != "/redfish/v1" || c.Resources[0].Path != "/redfish/v1" {
		t.Error("readings of one parse share a machine")
	}
}

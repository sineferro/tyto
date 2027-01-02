// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"testing"

	panics "github.com/sineferro/libhootl/process/caught"
)

// A panic that a unit of the node ends with is told to whoever asked for panics, once, and crashes the unit as before.
func TestACaughtPanicIsTold(t *testing.T) {
	var told []panics.Caught
	panics.Tell(func(c panics.Caught) { told = append(told, c) })
	defer panics.Tell(nil)
	crashes := 0
	func() { defer caught(func() { crashes++ }) }()
	if crashes != 0 || len(told) != 0 {
		t.Fatal(crashes, told)
	}
	func() {
		defer caught(func() { crashes++ })
		panic("what it was")
	}()
	if crashes != 1 || len(told) != 1 || len(told[0].Frames) == 0 || told[0].Frames[0].File != "caught_test.go" {
		t.Errorf("%d crashes, told %+v", crashes, told)
	}
}

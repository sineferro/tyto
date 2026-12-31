// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"testing"
)

func TestLevelApart(t *testing.T) {
	t.Parallel()
	r := modelServed(t, levelRig(t, "counted", countedApart()...))
	const reading = "/TemperatureReadingsCelsius/0/Reading"
	if got := servedLiteral(t, r, countedThermal, reading); got != "41.0" {
		t.Fatalf("at L1 the listed reading shows %s, want its captured 41.0", got)
	}
	operated(t, r.n, "hold", `{"signal":"card1.temp0","value":"45"}`)
	moved := servedLiteral(t, r, countedThermal, reading)
	if moved == "41.0" {
		t.Fatal("held at 45, the listed reading still shows its captured literal")
	}
	t.Run("a move to a level that holds the place with its quantity goes on from the machine", func(t *testing.T) {
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		if got := servedLiteral(t, r, countedThermal, reading); got != moved {
			t.Errorf("at L2 the listed reading shows %s, want the machine's %s", got, moved)
		}
	})
	t.Run("a move back to the level that holds it apart shows the machine's value, not the captured literal", func(t *testing.T) {
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b1"}`)
		if got := servedLiteral(t, r, countedThermal, reading); got != moved {
			t.Errorf("back at L1 the listed reading shows %s, want the machine's %s", got, moved)
		}
	})
}

// An act that cannot wait for the node's clock may come as the move before it has just been made.
func TestHurryOfAnOpenDoor(t *testing.T) {
	b := &barrier{}
	b.hurry()
	if err := b.waitsUntil().Err(); err != nil {
		t.Errorf("the waits of a request that no move waits for have ended: %v", err)
	}
}

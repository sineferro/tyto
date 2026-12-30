// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package controller

import (
	"fmt"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/machinetest"
)

// Reading every entry of a report, on a clock that moves between the reads, looks at each entry once.
func TestReportsReadLooksAtOneEntry(t *testing.T) {
	const n = 50
	at := time.Unix(100, 0)
	clk := clock.NewDriven(at)
	state := map[statekey.Key]machine.Value{}
	var entries []Entry
	for i := range n {
		q := fmt.Sprintf("part%d.temp", i)
		state[statekey.Quantity(q)] = machine.Value{Text: "1", Validity: machine.Valid}
		entries = append(entries, Entry{ID: fmt.Sprint(i), Of: q, Every: time.Second, Captured: at})
	}
	r, err := NewReports(machinetest.New(clk, state), clk, entries)
	if err != nil {
		t.Fatal(err)
	}
	looked := 0
	defer onLook(func() { looked++ })()
	for _, e := range entries {
		clk.Advance(time.Second)
		if _, shown, _ := r.Read(e.ID); !shown.Equal(clk.Now()) {
			t.Fatalf("entry %s is of %v at %v", e.ID, shown, clk.Now())
		}
	}
	if looked != n {
		t.Errorf("%d reads looked at %d entries", n, looked)
	}
}

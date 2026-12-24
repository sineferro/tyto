// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"testing"
	"time"

	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
	surf "github.com/sineferro/tyto/view/life"
)

// awaitSurface waits for the node's surface to be in want, and gives its status.
func awaitSurface(t *testing.T, n *Node, want surf.State) surf.Status {
	t.Helper()
	s := n.surfaceNow()
	for {
		changed := s.Changed()
		if st := s.Status(); st.State == want {
			return st
		}
		select {
		case <-changed:
		case <-time.After(surfaceWait):
			t.Fatalf("the surface is %s, never %s", s.Status().State, want)
		}
	}
}

// bmcBooted has the controller of n boot to its end.
func bmcBooted(t *testing.T, n *Node) {
	t.Helper()
	testkit.Must(t, n.clk.Advance(n.model.bootTime("bmc")))
}

// bmcBricked pulls the BMC of r as its image is written.
func bmcBricked(t *testing.T, r *replay) {
	t.Helper()
	images := []machine.FlashImage{{Component: "bmc", Firmware: "image", Version: "2.0", For: time.Minute}}
	if got := r.n.model.m.Do(machine.Command{From: machine.Source{Kind: machine.Controller, ID: "bmc"},
		Act: machine.Flash{Images: images}}); got.Outcome != machine.Applied {
		t.Fatalf("the flash is %+v", got)
	}
	operated(t, r.n, "reseat", `{"component":"bmc"}`)
	if !r.n.current().Down() {
		t.Fatal("a BMC pulled as its image was written still answers")
	}
}

// snapshotAgain is a snapshot of the machine's part m and the controllers' states ds, in the node's form.
func snapshotAgain(t *testing.T, m []byte, ds map[string]controller.Durable) []byte {
	t.Helper()
	again := snapshotForm{Format: 1, Machine: jsontext.Value(m), Controllers: map[string]jsontext.Value{}}
	for id, d := range ds {
		enc, err := d.Encode()
		if err != nil {
			t.Fatalf("an accepted controller does not write again: %v", err)
		}
		again.Controllers[id] = enc
	}
	out, err := jsonv2.Marshal(again, jsonv2.Deterministic(true))
	if err != nil {
		t.Fatalf("an accepted snapshot does not write again: %v", err)
	}
	return out
}

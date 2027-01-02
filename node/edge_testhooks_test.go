// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package node

import (
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sineferro/updraft/edgeapi"

	"github.com/sineferro/tyto/machine"
)

// Most nodes never have a plant, and pay nothing for one: the edge calls are made when somebody asks for them.
func TestEdgeIsMadeWhenAskedFor(t *testing.T) {
	n := modelServed(t, levelRig(t, "gpu-node")).n
	ask := func(path string) {
		n.adminHandler().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", path, nil))
	}
	if ask("/admin/v1/status"); n.edges.server != nil {
		t.Error("it has the edge calls before anybody asked")
	}
	ask("/v0/edge")
	if first := n.edges.server; first == nil {
		t.Error("it has none after they were asked for")
	} else if ask("/v0/edge"); n.edges.server != first {
		t.Error("each request makes them anew")
	}
}

// A hall at rest writes nothing: a step that says what the machine already has makes no act on it. A node whose clock cannot
// be moved takes no scale from its plant.
func TestEdgeAtRest(t *testing.T) {
	r := modelServed(t, levelRig(t, "gpu-node"))
	link, made := r.n.edge, 0
	act := link.act
	link.act = func(a machine.Act) machine.Result { made++; return act(a) }
	number := uint64(0)
	step := func(power ...bool) edgeapi.Stepped {
		t.Helper()
		number++
		a, err := link.Step(t.Context(), edgeapi.Step{Driver: "plant-1", Number: number, Scale: new(1.0), Power: power,
			In: edgeapi.In{Air: edgeapi.Air{Temperature: 30, Sensor: 30, Stream: edgeapi.Stream{Told: true, Flow: 0.05}}}})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	step(true, false)
	first := made
	step(true, false)
	step(true, false)
	if first == 0 || made != first {
		t.Errorf("the first step made %d acts, and two more of the same made %d", first, made-first)
	}
	r.n.cfg.Host = new(HostVM)
	number++
	a, err := link.Step(t.Context(), edgeapi.Step{Driver: "plant-1", Number: number, Scale: new(5.0),
		Power: slices.Repeat([]bool{true}, 2), In: edgeapi.In{Air: edgeapi.Air{Temperature: 30, Sensor: 30}}})
	if err != nil || a.Scale != 1 || link.Edge().SetsScale {
		t.Errorf("a node with a VM answers a scale of %v, %v", a.Scale, err)
	}
	r.n.cfg.Host = nil
}

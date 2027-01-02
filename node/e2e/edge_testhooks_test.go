// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/updraft/edgeapi"
	"github.com/sineferro/updraft/edgeapi/edgetest"

	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/nodeapi"
)

// plant is the client of a node's edge, with the clock that the node goes by.
type plant struct {
	*edgeapi.Client
	t      testing.TB
	of     edgeapi.Edge
	clk    *clock.Driven
	number uint64
}

func (p *plant) Silence(passed time.Duration) { p.clk.Advance(passed) }

func plantOf(t testing.TB, r *replay) *plant {
	t.Helper()
	c, err := edgeapi.Dial("http://"+r.n.AdminAddr().String(), func() string { return nodetest.AdminSecret }, nil)
	testkit.Must(t, err)
	t.Cleanup(c.Close)
	of, err := c.Edge(t.Context())
	testkit.Must(t, err)
	return &plant{Client: c, t: t, of: of, clk: r.clk}
}

// next is a step with every cord live, air at 30 C by 3 m3/min, and coolant at 40 C.
func (p *plant) next(change ...func(*edgeapi.Step)) edgeapi.Step {
	p.number++
	in := edgeapi.Step{Driver: "plant-1", Number: p.number, Power: slices.Repeat([]bool{true}, len(p.of.Cords)),
		In: edgeapi.In{Air: edgeapi.Air{Temperature: 30, Sensor: 30, Stream: edgeapi.Stream{Told: true, Flow: 0.05}},
			Coolant: make([]edgeapi.Coolant, p.of.Circuits)}}
	for i := range in.Coolant {
		in.Coolant[i] = edgeapi.Coolant{Temperature: 40, Stream: edgeapi.Stream{Told: true, Flow: 5e-5}}
	}
	for _, c := range change {
		c(&in)
	}
	return in
}

func (p *plant) step(change ...func(*edgeapi.Step)) edgeapi.Stepped {
	p.t.Helper()
	in := p.next(change...)
	a, err := p.Step(p.t.Context(), in)
	testkit.Must(p.t, err)
	testkit.Must(p.t, a.Check(in, p.of))
	return a
}

func dark(cord ...int) func(*edgeapi.Step) {
	return func(s *edgeapi.Step) {
		for _, i := range cord {
			s.Power[i] = false
		}
	}
}

// textOf is what the machine has at a key, "" for nothing.
func textOf(r *replay, key statekey.Key) string {
	v, _ := r.n.Machine().View().Value(key)
	return v.Text
}

// fed says whether the supply has power, by whether its load can be read.
func fed(r *replay, psu string) bool {
	v, _ := r.n.Machine().View().Value(statekey.Quantity(psu + ".load"))
	return v.Validity == machine.Valid
}

func TestEdgeSuite(t *testing.T) {
	cfg := levelRig(t, "liquid-tray")
	skipped := edgetest.Run(t, func(tb testing.TB) edgetest.Server {
		return plantOf(tb, modelServed(tb.(*testing.T), cfg))
	})
	if len(skipped) > 0 {
		t.Errorf("the suite left out %v", skipped)
	}
}

// What the plant gives is what the machine goes by, a dark cord is a lost feed, and what the machine draws and gives off goes
// back to the plant.
func TestEdgeDrives(t *testing.T) {
	r := modelServed(t, levelRig(t, "gpu-node"))
	p := plantOf(t, r)
	if p.of.Mode != edgeapi.Free || !p.of.SetsScale || p.of.TakesCap || p.of.Circuits != 0 ||
		!slices.Equal(p.of.Cords, []string{"feed-a", "feed-b"}) {
		t.Errorf("the edge is %+v", p.of)
	}
	p.step()
	if in, flow := textOf(r, statekey.Input("chassis.inlet")), textOf(r, statekey.Input("chassis.airflow")); in != "30" ||
		flow != "3" {
		t.Errorf("the machine is given an inlet of %q C and %q m3/min, want 30 and 3", in, flow)
	}
	r.clk.Advance(5 * time.Second)
	both := p.step().Out
	if draw := signalOf(t, r, "chassis.draw"); draw <= 0 || both.Feeds[0]+both.Feeds[1] != draw || both.Exhaust <= 0 ||
		both.Speed <= 0 {
		t.Errorf("the machine draws %v W and tells %+v", draw, both)
	}
	one := p.step(dark(1)).Out
	if one.Feeds[1] != 0 || one.Feeds[0] <= 0 || fed(r, "psu4") || !fed(r, "psu1") {
		t.Errorf("with feed-b dark the machine tells %+v", one)
	}
	before := textOf(r, statekey.Region("host", statekey.PowerRegion))
	p.step(dark(0))
	if after := textOf(r, statekey.Region("host", statekey.PowerRegion)); after != before || before == statekey.PowerOff {
		t.Errorf("as power changed cords the host went from %q to %q", before, after)
	}
	if fed(r, "psu1") || !fed(r, "psu4") {
		t.Errorf("with the dark cord changed the feeds are not")
	}
	p.step(dark(0, 1))
	if at := textOf(r, statekey.UnitPower); at != statekey.ACOff {
		t.Errorf("with both cords dark the machine is %q", at)
	}
	p.step()
	if !fed(r, "psu1") || !fed(r, "psu4") || textOf(r, statekey.UnitPower) == statekey.ACOff {
		t.Errorf("with both cords live again a feed is still lost")
	}
}

// The edge asks for the operator's token.
func TestEdgeToken(t *testing.T) {
	r := modelServed(t, levelRig(t, "gpu-node"))
	c, err := edgeapi.Dial("http://"+r.n.AdminAddr().String(), func() string { return "another" }, nil)
	testkit.Must(t, err)
	defer c.Close()
	if of, err := c.Edge(t.Context()); err == nil {
		t.Errorf("another token reads %+v", of)
	}
}

// A flow that the plant no longer tells is taken back.
func TestEdgeUntold(t *testing.T) {
	r := modelServed(t, levelRig(t, "gpu-node"))
	p := plantOf(t, r)
	p.step()
	p.step(func(s *edgeapi.Step) { s.Air.Stream = edgeapi.Stream{} })
	if flow := textOf(r, statekey.Input("chassis.airflow")); flow != "" {
		t.Errorf("a flow that nobody tells is given as %q", flow)
	}
}

// An input is set again only where it moved far enough from what the machine has.
func TestEdgeThresholds(t *testing.T) {
	r := modelServed(t, levelRig(t, "gpu-node"))
	p := plantOf(t, r)
	p.step()
	air := func(c, flow float64) func(*edgeapi.Step) {
		return func(s *edgeapi.Step) { s.Air.Temperature, s.Air.Flow = c, flow }
	}
	for _, row := range []struct {
		c, flow        float64
		inlet, airflow string
	}{
		{30.2, 0.0504, "30", "3"},
		{30.3, 0.051, "30.3", "3.06"},
	} {
		p.step(air(row.c, row.flow))
		if inlet, flow := textOf(r, statekey.Input("chassis.inlet")), textOf(r, statekey.Input("chassis.airflow")); inlet !=
			row.inlet || flow != row.airflow {
			t.Errorf("after %v C and %v m3/s the machine has %q and %q", row.c, row.flow, inlet, flow)
		}
	}
}

// While a plant drives it, whoever else would say the same facts is refused, and is free again once the plant leaves or falls
// silent. The machine keeps what it was told last.
func TestEdgeLinked(t *testing.T) {
	r := modelServed(t, levelRig(t, "gpu-node"))
	p := plantOf(t, r)
	acts := map[string]string{
		"input":      `{"signal":"chassis.inlet","value":"20"}`,
		"inputs":     `{"inputs":[{"signal":"gpu1.load","value":"1"},{"signal":"chassis.airflow","value":"4"}]}`,
		"ac-loss":    `{"feed":"feed-a"}`,
		"ac-restore": `{"feed":"feed-a"}`,
	}
	send := func(status int, because ...string) {
		t.Helper()
		for act, body := range acts {
			adminWant(t, r.n, status, "POST", "/admin/v1/machine/"+act, body, because...)
		}
		adminWant(t, r.n, map[int]int{204: 200, 409: 409}[status], "POST", "/admin/v1/clock/scale", `{"scale":0}`,
			because...)
	}
	free := func() {
		t.Helper()
		adminWant(t, r.n, 204, "POST", "/admin/v1/machine/input", acts["input"])
		adminWant(t, r.n, 204, "POST", "/admin/v1/machine/ac-loss", acts["ac-loss"])
		adminWant(t, r.n, 204, "POST", "/admin/v1/machine/ac-restore", acts["ac-restore"])
		adminWant(t, r.n, 200, "POST", "/admin/v1/clock/scale", `{"scale":1}`)
	}
	free()
	p.step(dark(1))
	send(409, edgeapi.Linked)
	if got := textOf(r, statekey.Input("gpu1.load")); got != "" {
		t.Errorf("a refused set of inputs gave a load of %q", got)
	}
	operated(t, r.n, "input", `{"signal":"gpu1.load","value":"1"}`)
	operated(t, r.n, "hold", `{"signal":"chassis.inlet","value":"50"}`)
	operated(t, r.n, "release", `{"signal":"chassis.inlet"}`)
	if err := p.Leave(t.Context(), "plant-1"); err != nil {
		t.Fatal(err)
	}
	if inlet := textOf(r, statekey.Input("chassis.inlet")); inlet != "30" || fed(r, "psu4") {
		t.Errorf("after the plant left the inlet is %q", inlet)
	}
	free()
	p.step()
	send(409, edgeapi.Linked)
	r.clk.Advance(edgeapi.Lease)
	free()
}

// The plant's scale is the node's, and 0 holds it.
func TestEdgeScale(t *testing.T) {
	r := modelServed(t, levelRig(t, "gpu-node"))
	p := plantOf(t, r)
	for _, want := range []float64{10, 0} {
		a := p.step(func(s *edgeapi.Step) { s.Scale = &want })
		var got nodeapi.Clock
		testkit.Must(t, json.Unmarshal([]byte(adminWant(t, r.n, 200, "GET", "/admin/v1/clock", "")), &got))
		if a.Scale != want || got.Scale != want {
			t.Errorf("a step of scale %v leaves the clock at %v and answers %v", want, got.Scale, a.Scale)
		}
	}
}

// A snapshot restored under a link is what the machine has until the next step, which gives it what the plant says again.
func TestEdgeRestore(t *testing.T) {
	r := modelServed(t, levelRig(t, "gpu-node"))
	p := plantOf(t, r)
	taken := nodetest.SnapshotOf(t, r.n)
	p.step(dark(1))
	adminWant(t, r.n, 204, "POST", "/admin/v1/restore", taken)
	if inlet := textOf(r, statekey.Input("chassis.inlet")); inlet != "" || !fed(r, "psu4") {
		t.Fatalf("after the restore the inlet is %q", inlet)
	}
	adminWant(t, r.n, 409, "POST", "/admin/v1/machine/ac-loss", `{"feed":"feed-a"}`, edgeapi.Linked)
	p.step(dark(1))
	if inlet := textOf(r, statekey.Input("chassis.inlet")); inlet != "30" || fed(r, "psu4") {
		t.Errorf("a step after the restore leaves the inlet at %q", inlet)
	}
}

// A machine without physics, and one that only replays, answer no-edge, and their operator is as free as ever.
func TestEdgeNone(t *testing.T) {
	for name, cfg := range map[string]rig{"no physics": levelRig(t, "pair"), "a replay": rootCfg(t, testkit.Loopback())} {
		t.Run(name, func(t *testing.T) {
			r := modelServed(t, cfg)
			c, err := edgeapi.Dial("http://"+r.n.AdminAddr().String(), func() string { return nodetest.AdminSecret }, nil)
			testkit.Must(t, err)
			defer c.Close()
			_, asked := c.Edge(t.Context())
			_, stepped := c.Step(t.Context(), edgeapi.Step{Driver: "plant-1", Number: 1, Power: []bool{}})
			for _, err := range []error{asked, stepped} {
				if no, is := errors.AsType[*edgeapi.Refusal](err); !is || no.Reason != edgeapi.NoEdge {
					t.Errorf("the edge answers %v", err)
				}
			}
		})
	}
}

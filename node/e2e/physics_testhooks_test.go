// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/nodeapi/bodies"
)

// heatedLevels are the changes that give the machine levels a GPU that warms.
func heatedLevels() []machines.Change {
	const tree = "platforms/levels/"
	return []machines.Change{
		machines.Replace(tree+"hardware.yaml", "  bmc: {kind: bmc, firmware: [image]}\n",
			"  bmc: {kind: bmc, firmware: [image]}\n  gpu5: {kind: gpu}\n  fan1: {kind: fan}\n"),
		machines.Replace(tree+"hardware.yaml", "wiring:\n", "signals:\n  gpu5.load: {from: 0, input: true}\n"+
			"  gpu5.temp0: {from: 40.0, kind: temperature}\n  gpu5.inlet: {from: 25, kind: temperature}\n"+
			"physics:\n  from: invented\n  air: {inlet: gpu5.inlet, streams: {main: {full: 5}}}\n"+
			"  movers: {fan1: {turning: 50}}\n"+
			"  parts:\n    gpu5: {idle: 70, busy: 700, load: load, while: host.power, stores: 900, passes: 40, toAir: 1,\n"+
			"      tells: {temperature: temp0}}\nwiring:\n"),
		machines.Write(tree+"layout.yaml", "apiVersion: roost/v1\nkind: Layout\nfrom: invented\nsize: [400, 100, 800]\nparts:\n"+
			"  fan1: {at: [100, 10, 50], size: [80, 80, 40]}\n  gpu5: {at: [100, 10, 300], size: [100, 80, 200]}\n"+
			"air:\n  main: {fans: [fan1], past: [gpu5]}\n"),
	}
}

func signalOf(t *testing.T, r *replay, signal string) float64 {
	t.Helper()
	v, _ := r.n.Machine().View().Value(statekey.Quantity(signal))
	at, err := strconv.ParseFloat(v.Text, 64)
	testkit.Must(t, err)
	return at
}

// What happens to a controller happens to no metal: over its reset and a move to another level the parts stay as warm as they
// were, and warm on.
func TestPhysicsOutlivesController(t *testing.T) {
	r := modelServed(t, levelRig(t, "levels", heatedLevels()...))
	signalGiven(t, r, "gpu5.load", "1")
	r.clk.Advance(10 * time.Second)
	last := signalOf(t, r, "gpu5.temp0")
	if last < 32 || last > 45 {
		t.Fatalf("ten seconds into its load a GPU is at %v C", last)
	}
	warmer := func(after string) {
		t.Helper()
		at := signalOf(t, r, "gpu5.temp0")
		if at < last || at > last+5 {
			t.Errorf("%s the GPU is at %v C, from %v", after, at, last)
		}
		last = at
	}
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
	r.clk.Advance(time.Second)
	warmer("over a reset of the controller")
	adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
	warmer("over a move to another level")
	r.clk.Advance(time.Second)
	warmer("a second later")
	r.clk.Advance(10 * time.Minute)
	if at := signalOf(t, r, "gpu5.temp0"); at < last+2 {
		t.Errorf("the GPU comes to %v C at last, from %v, as if its load had gone", at, last)
	}
}

// Nor do they end what a limit does to a part.
func TestThrottleOutlivesController(t *testing.T) {
	const hardware = "platforms/levels/hardware.yaml"
	r := modelServed(t, levelRig(t, "levels", append(heatedLevels(),
		machines.Replace(hardware, "physics:\n", "  gpu5.power: {from: 70.0, kind: power}\n"+
			"  gpu5.cap: {from: \"past(gpu5.temp0.upper-critical, 400, 700)\", kind: power}\nlimits:\n"+
			"  gpu-hot: {of: gpu5.temp0, from: invented, upper-critical: 45, hysteresis: 20}\nphysics:\n"),
		machines.Replace(hardware, "tells: {temperature: temp0}", "cap: cap, tells: {temperature: temp0, power: power}"))...))
	signalGiven(t, r, "gpu5.load", "1")
	r.clk.Advance(10 * time.Minute)
	throttled := func(after string) {
		t.Helper()
		for range 5 {
			_, passed := r.n.Machine().View().Value(statekey.Limit("gpu5.temp0", statekey.UpperCritical))
			if w := signalOf(t, r, "gpu5.power"); w != 400 || !passed {
				t.Fatalf("%s the GPU draws %v W, its limit passed: %v", after, w, passed)
			}
			r.clk.Advance(time.Second)
		}
	}
	throttled("after ten minutes under load")
	adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
	throttled("over a reset of the controller")
	adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
	throttled("over a move to another level")
}

// What a site gives a machine at its edge by the operator API is what the machine goes by, and what it tells there adds up:
// a branch of the coolant warms by the heat that goes into it, and all that is drawn leaves by one way or another.
func TestPhysicsEdge(t *testing.T) {
	r := modelServed(t, levelRig(t, "liquid-tray"))
	for _, in := range [][2]string{{"gpu1.load", "1"}, {"gpu2.load", "1"}, {"gpu3.load", "1"}, {"host.inlet", "22"},
		{"host.supply", "30"}, {"host.flow-left", "2"}, {"host.flow-right", "2.5"}} {
		signalGiven(t, r, in[0], in[1])
	}
	r.clk.Advance(30 * time.Minute)
	of := func(signal string) float64 { return signalOf(t, r, "host."+signal) }
	const capacity = 4.05e6 / 60000 // of the tray's coolant, in J/K for each l
	if heat, by := of("heat-left"), of("return")-30; by < 5 || math.Abs(heat-2*capacity*by) > 0.06*2*capacity {
		t.Errorf("%v W go into a branch of 2 l/min that comes back %v K warmer", heat, by)
	}
	if left, right := of("heat-left"), of("heat-right"); left < right+300 || right < 600 {
		t.Errorf("%v W go into the branch with two GPUs at work and %v W into that with one", left, right)
	}
	draw, out := of("draw"), of("heat-left")+of("heat-right")+of("exhaust")+of("shed")
	if draw < 2000 || math.Abs(draw-out) > 0.5 || of("exhaust") <= 0 {
		t.Errorf("%v W are drawn and %v W leave", draw, out)
	}
	// Nothing tells these fans a speed, so they turn by the default curve of their file: above its least, and not all out.
	if of("speed") <= 0.2 || of("speed") >= 1 || of("passes-left") != 1 || of("passes-right") != 1 {
		t.Errorf("the fans are at %v and the branches pass %v and %v l/min at 1 kPa, want between 0.2 and 1, and 1 of each",
			of("speed"), of("passes-left"), of("passes-right"))
	}
	was := signalOf(t, r, "gpu1.temp0")
	signalGiven(t, r, "host.supply", "40")
	r.clk.Advance(30 * time.Minute)
	if at := signalOf(t, r, "gpu1.temp0"); at < was+8 || at > was+10 {
		t.Errorf("with coolant that comes 10 K warmer a GPU is at %v C, from %v", at, was)
	}
}

// With its host off a machine tells whoever stands around it what still crosses its edge, now and as it changes, while Redfish
// shows for its sensors without power what the platform has it show.
func TestPhysicsEdgeOff(t *testing.T) {
	r := modelServed(t, levelRig(t, "liquid-tray"))
	signalGiven(t, r, "gpu1.load", "1")
	r.clk.Advance(10 * time.Minute)
	operated(t, r.n, "button-hold", `{"computer":"host"}`)
	r.clk.Advance(2 * time.Second)
	var was bodies.MachineState
	testkit.Must(t, json.Unmarshal([]byte(adminWant(t, r.n, 200, "GET", "/admin/v1/machine", "")), &was))
	r.clk.Advance(time.Minute)
	var then bodies.MachineChanges
	testkit.Must(t, json.Unmarshal([]byte(adminWant(t, r.n, 200, "GET",
		"/admin/v1/machine/changes?after="+strconv.FormatUint(was.Seq, 10), "")), &then))
	told := func(in map[string]float64, v bodies.MachineValue) {
		signal, _ := strings.CutPrefix(v.Key, "q:host.")
		if signal != "draw" && signal != "heat-left" {
			return
		}
		if v.Value == nil || v.Validity != "" {
			t.Fatalf("%s is told as %q with the host off", v.Key, v.Validity)
		}
		n, err := strconv.ParseFloat(*v.Value, 64)
		testkit.Must(t, err)
		in[signal] = n
	}
	before, after := map[string]float64{}, map[string]float64{}
	for _, v := range was.State {
		told(before, v)
	}
	for _, v := range then.Changes {
		told(after, v.MachineValue)
	}
	if before["draw"] != 0 || before["heat-left"] < 100 || after["heat-left"] >= before["heat-left"] {
		t.Errorf("%v W are drawn, and %v W go into a branch and then %v W, want 0 and a tray that cools", before["draw"],
			before["heat-left"], after["heat-left"])
	}
	for _, sensor := range []string{"Total_Power", "Return"} {
		if reading := servedLiteral(t, r, heatSensors+sensor, "/Reading"); reading != "null" {
			t.Errorf("%s reads %s with the host off, want null, which the platform shows then", sensor, reading)
		}
	}
}

// A family that shows the last reading of a sensor without power shows that, and not what crosses the edge now.
func TestPhysicsEdgeOffShowsLast(t *testing.T) {
	r := modelServed(t, levelRig(t, "liquid-tray", machines.Replace("families/limited.yaml",
		`{reading: "null", state: UnavailableOffline}`, "{reading: last}")))
	signalGiven(t, r, "gpu1.load", "1")
	r.clk.Advance(10 * time.Minute)
	last := servedLiteral(t, r, heatSensors+"Total_Power", "/Reading")
	operated(t, r.n, "button-hold", `{"computer":"host"}`)
	r.clk.Advance(time.Minute)
	if got := servedLiteral(t, r, heatSensors+"Total_Power", "/Reading"); got != last || last != "1263.2" {
		t.Errorf("Total_Power reads %s with the host off, want the %s that it read last", got, last)
	}
}

// One that starts with its host off tells it from the first moment on.
func TestPhysicsEdgeOffAtStart(t *testing.T) {
	r := modelServed(t, levelRig(t, "liquid-tray", machines.Replace("machines/liquid-tray.yaml", `PowerState: "On"`,
		`PowerState: "Off"`)))
	const draw = `{"key":"q:host.draw","value":"0.0"}`
	if state := adminWant(t, r.n, 200, "GET", "/admin/v1/machine", ""); !strings.Contains(state, draw) {
		t.Errorf("a machine that starts with its host off does not tell %s: %s", draw, state)
	}
}

// At the speed of the wall clock too the metal warms by itself, with nobody reading.
func TestPhysicsRealTime(t *testing.T) {
	cfg := levelRig(t, "gpu-node")
	n := servingOn(t, cfg, clock.Real())
	r := &replay{Replay: nodetest.ReplayAt(t, n.RedfishAddr().String()), n: n}
	seq := n.Machine().View().Seq()
	signalGiven(t, r, "gpu5.load", "1")
	for warm := false; !warm; {
		batches, more, _ := n.Machine().Events(seq)
		for _, b := range batches {
			seq = b.Last()
		}
		if warm = signalOf(t, r, "gpu5.temp0") > 31; !warm {
			nodetest.Within(t, more)
		}
	}
	if at := sensed(t, r, "GPU5_Temp"); at <= 31 {
		t.Errorf("the GPU is at %v C", at)
	}
}

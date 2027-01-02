// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/physics"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

// heated is a machine of the test roost with its physics, its host on, that starts with the signals of shown as captured.
func heated(t testing.TB, name string, shown map[string]string, change ...func(*platform.Platform)) (*machine.Core,
	*clock.Driven) {
	t.Helper()
	m, clk, err := heatedAt(name, shown, change...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Stop)
	return m, clk
}

func heatedAt(name string, shown map[string]string, change ...func(*platform.Platform)) (*machine.Core, *clock.Driven, error) {
	tree := os.DirFS(filepath.Join("..", "testing", "roost", "platforms", name))
	p, err := platform.Load(tree, platform.Selection{Bundle: "b1"})
	if err != nil {
		return nil, nil, err
	}
	for _, c := range change {
		c(p)
	}
	clk := clock.NewDriven(epoch)
	cfg := machine.Config{SKU: name, Hardware: &p.Hardware, Physics: p.Physics, Clock: clk, Seed: 7, History: 1 << 16,
		State: map[statekey.Key]machine.Value{hostPower: valid(statekey.PowerOn), statekey.Serial("gpu1"): valid("SN-1")}}
	for id, text := range shown {
		cfg.State[statekey.Quantity(id)] = valid(text)
	}
	if cfg.State, _, err = machine.Start(cfg, "host"); err != nil {
		return nil, nil, err
	}
	m, err := machine.New(cfg)
	return m, clk, err
}

// reads is what a signal of m reads now.
func reads(t testing.TB, m machine.Machine, id string) float64 {
	t.Helper()
	v, _ := m.View().Value(statekey.Quantity(id))
	n, err := strconv.ParseFloat(v.Text, 64)
	if err != nil {
		t.Fatalf("%s reads %+v", id, v)
	}
	return n
}

// part is the part of p's physics that has name.
func part(p *platform.Platform, name string) *physics.Part {
	return &p.Physics.Parts[slices.IndexFunc(p.Physics.Parts, func(of physics.Part) bool { return of.Name == name })]
}

func remove(part string) machine.Command {
	return cmd(operator, machine.Fault{Target: part, Name: statekey.FaultAbsent})
}

func putBack(part string) machine.Command {
	return cmd(operator, machine.Fault{Target: part, Name: statekey.FaultAbsent, Clear: true})
}

func loaded(t testing.TB, m *machine.Core) {
	t.Helper()
	for i := range 8 {
		applied(t, m, give("gpu"+strconv.Itoa(i+1)+".load", "1"))
	}
}

// The readings of a capture stand until something that the parts go by changes, and then the metal goes on from there. What no
// capture shows starts at rest.
func TestPhysicsStart(t *testing.T) {
	m, clk := heated(t, "gpu-node", map[string]string{"gpu1.temp0": "51.0", "gpu1.power": "123.45"})
	stands := func(when string) {
		if v, _ := m.View().Value(statekey.Quantity("gpu1.temp0")); v.Text != "51.0" {
			t.Errorf("%s: a captured temperature reads %q, want 51.0 as captured", when, v.Text)
		}
		if at := reads(t, m, "gpu1.power"); at != 123.45 {
			t.Errorf("%s: a captured power reads %v", when, at)
		}
		if at := reads(t, m, "gpu2.temp0"); at < 26 || at > 35 { // its definition says 40
			t.Errorf("%s: an idle GPU of which no capture tells is at %v C", when, at)
		}
	}
	stands("at the start")
	clk.Advance(time.Hour)
	stands("an hour later")
	applied(t, m, give("gpu8.load", "0.5"))
	clk.Advance(2 * time.Second)
	if at := reads(t, m, "gpu1.temp0"); at < 48 || at >= 51 {
		t.Errorf("an idle GPU captured at 51 C is at %v C two steps after the machine woke, want it to cool from there", at)
	}
	if at := reads(t, m, "gpu1.power"); at != 70 {
		t.Errorf("an idle GPU draws %v W, want 70", at)
	}
	clk.Advance(time.Hour)
	if at := reads(t, m, "gpu1.temp0"); at > 35 {
		t.Errorf("an idle GPU is at %v C in the end", at)
	}
}

// A capture of a GPU that its limit throttled stands as any other: the limit is passed from the start on, and the cap with it.
func TestPhysicsStartThrottled(t *testing.T) {
	m, clk := heated(t, "gpu-node", map[string]string{"gpu1.temp0": "95.0", "gpu1.power": "400.0"})
	clk.Advance(time.Hour)
	if at, w := reads(t, m, "gpu1.temp0"), reads(t, m, "gpu1.power"); at != 95 || w != 400 {
		t.Errorf("a GPU captured at 95 C and 400 W is at %v C and %v W an hour later", at, w)
	}
	if limit, one := reads(t, m, "gpu1.cap"), reads(t, m, "gpu2.cap"); limit != 400 || one != 700 {
		t.Errorf("a GPU captured past its limit has a cap of %v W, and another one of %v, want 400 and 700", limit, one)
	}
}

// A flow that is given is the flow, also at the number that the signal has by itself, which is not what the fans have pass.
func TestPhysicsStartGivenFlow(t *testing.T) {
	m, clk := heated(t, "gpu-node", nil)
	was := reads(t, m, "gpu1.temp0")
	applied(t, m, give("chassis.airflow", "0"))
	clk.Advance(time.Minute)
	if at := reads(t, m, "gpu1.temp0"); at < was+2 {
		t.Errorf("a minute after all air was stopped a GPU is at %v C, from %v", at, was)
	}
}

// A part in the statechart draws by a power of its own, and one that is not there by the AC.
func TestPhysicsOwnPower(t *testing.T) {
	m, clk := heated(t, "gpu-node", nil, func(p *platform.Platform) {
		p.Hardware.Statechart["gpu1"] = platform.Chart{Parent: "host", Regions: []string{"power"},
			ParentEvents: map[string]string{"power-off": platform.Propagate}}
		part(p, "gpu1").While, part(p, "gpu2").While = "", ""
	})
	applied(t, m, give("gpu1.load", "1"), give("gpu2.load", "1"), cmd(operator, machine.Power{Computer: "host", Op: machine.Off}))
	clk.Advance(time.Minute)
	if off, on := physicsOf(t, m).Told["gpu1.power"], physicsOf(t, m).Told["gpu2.power"]; off != "0.0" || on != "700.0" {
		t.Errorf("a GPU whose own power is off draws %s W, and one that has none %s", off, on)
	}
}

// Fans that go by a temperature which no capture shows find another than its definition's 40 C once the metal has started, also
// one so little below that they would wait before they slow down. That is the start, and no change that ends it.
func TestPhysicsStartFans(t *testing.T) {
	for _, inlet := range []string{"25", "33.5"} {
		shown := map[string]string{"gpu1.temp0": "29.1", "gpu1.power": "123.45"}
		m, clk := heated(t, "gpu-node", shown, func(p *platform.Platform) {
			p.Hardware.Signals["chassis.inlet"] = platform.Signal{From: inlet, Input: true}
		})
		clk.Advance(time.Hour)
		if w, at := reads(t, m, "gpu1.power"), reads(t, m, "gpu1.temp0"); w != 123.45 || at != 29.1 {
			t.Errorf("at %s C, an hour after the start a GPU reads %v W and %v C, want 123.45 and 29.1 as captured", inlet, w, at)
		}
		hot, speed := reads(t, m, "chassis.hottest"), reads(t, m, "chassis.fans")
		if hot < 29.1 || hot >= 40 || math.Abs(speed-hot/100) > 0.0051 {
			t.Errorf("at %s C the hottest GPU is at %v C and the fans go at %v", inlet, hot, speed)
		}
	}
}

// A signal's own noise is no change, or no capture would stand for a second.
func TestPhysicsStartNoise(t *testing.T) {
	t.Run("of a captured sensor, by which its part starts", func(t *testing.T) {
		m, clk := heated(t, "gpu-node", map[string]string{"gpu1.temp0": "51"}, func(p *platform.Platform) {
			p.Hardware.Signals["gpu1.heat"] = platform.Signal{From: "40.0"}
			p.Hardware.Signals["gpu1.temp0"] = platform.Signal{From: "noise(gpu1.heat, 0.5)"}
			part(p, "gpu1").Tells = map[string]string{physics.Temperature: "gpu1.heat"}
		})
		applied(t, m, give("gpu8.load", "0.5"))
		clk.Advance(2 * time.Second)
		if at := reads(t, m, "gpu1.heat"); at < 48 || at >= 51 {
			t.Errorf("a GPU captured at 51 C is at %v C two seconds after the machine woke", at)
		}
	})

	m, clk := heated(t, "gpu-node", map[string]string{"gpu1.temp0": "51"}, func(p *platform.Platform) {
		p.Hardware.Signals["chassis.inlet"] = platform.Signal{From: "noise(25, 0.5)"}
	})
	clk.Advance(time.Hour)
	if at := reads(t, m, "gpu1.temp0"); at != 51 {
		t.Errorf("a captured temperature reads %v after an hour in which nothing happened", at)
	}
}

// Load warms a part, a fan that is out warms it more, and all of it goes back.
func TestPhysicsLoad(t *testing.T) {
	m, clk := heated(t, "gpu-node", nil)
	idle, slow := reads(t, m, "gpu1.temp0"), reads(t, m, "fan1.speed")
	loaded(t, m)
	clk.Advance(10 * time.Minute)
	busy, rpm := reads(t, m, "gpu1.temp0"), reads(t, m, "fan1.speed")
	if reads(t, m, "gpu1.power") != 700 || busy < idle+20 || reads(t, m, "chassis.draw") < 8*700 || rpm < 2*slow {
		t.Errorf("under load a GPU is at %v C, from %v, and a fan turns at %v", busy, idle, rpm)
	}
	applied(t, m, remove("fan1"))
	clk.Advance(10 * time.Minute)
	if at := reads(t, m, "gpu1.temp0"); at < busy+3 {
		t.Errorf("with a fan out a GPU is at %v C, from %v", at, busy)
	}
	applied(t, m, putBack("fan1"))
	clk.Advance(10 * time.Minute)
	if at := reads(t, m, "gpu1.temp0"); at != busy {
		t.Errorf("with its fan back a GPU is at %v C, want %v", at, busy)
	}
	applied(t, m, cmd(operator, machine.Condition{Component: "fan1", Health: statekey.HealthCritical}))
	clk.Advance(3 * time.Second)
	if at := reads(t, m, "fan1.speed"); at != 0 {
		t.Errorf("a fan that is broken turns at %v", at)
	}
}

// Warmer air at the inlet has the fans turn faster and draw more, by the curve of the hardware file. All of it comes to rest in
// minutes and stays there to the last digit, for the hour that follows. Once the air is cool again so are the parts, and the fans
// slow down.
func TestPhysicsFans(t *testing.T) {
	ids := []string{"chassis.warmth", "chassis.fans", "fan1.speed", "fan1.power", "chassis.draw", "gpu1.temp0", "gpu5.temp0"}
	all := func(m *machine.Core) (out []float64) {
		for _, id := range ids {
			out = append(out, reads(t, m, id))
		}
		return out
	}
	for _, load := range []string{"0.3", "0.8", "1"} { // at the first two, fans that did not wait would come and go for ever
		m, clk := heated(t, "gpu-node", nil)
		for i := range 8 {
			applied(t, m, give("gpu"+strconv.Itoa(i+1)+".load", load))
		}
		var before []float64
		for _, inlet := range []string{"25", "33", "40", "25"} {
			applied(t, m, give("chassis.inlet", inlet))
			clk.Advance(10 * time.Minute)
			rest := all(m)
			for range 60 * 60 {
				clk.Advance(time.Second)
				if now := all(m); !slices.Equal(now, rest) {
					t.Fatalf("at a load of %s and %s C, %v were %v and are %v", load, inlet, ids, rest, now)
				}
			}
			for i, id := range ids {
				if before != nil && (rest[i] > before[i]) != (inlet != "25") {
					t.Errorf("at a load of %s, with the air at %s C, %s goes from %v to %v", load, inlet, id, before[i], rest[i])
				}
			}
			before = rest
		}
	}
}

// A GPU that is out has no sensor to go by, so the fans turn as fast as they can until it is back.
func TestPhysicsLostSensor(t *testing.T) {
	m, clk := heated(t, "gpu-node", nil)
	clk.Advance(time.Minute)
	own := reads(t, m, "chassis.fans")
	applied(t, m, remove("gpu3"))
	clk.Advance(2 * time.Second)
	if at, rpm := reads(t, m, "chassis.fans"), reads(t, m, "fan1.speed"); own > 0.4 || at != 1 || rpm != 12000 {
		t.Errorf("with a GPU out the fans go at %v and %v 1/min, from %v", at, rpm, own)
	}
	applied(t, m, putBack("gpu3"))
	clk.Advance(10 * time.Minute)
	if at := reads(t, m, "chassis.fans"); at > 0.4 {
		t.Errorf("once it is back the fans go at %v", at)
	}
}

// Dirt on a sink warms its part, and cleaning it cools it again.
func TestPhysicsFoul(t *testing.T) {
	m, clk := heated(t, "liquid-tray", nil)
	for _, g := range []string{"gpu1", "gpu2", "gpu3", "gpu4"} {
		applied(t, m, give(g+".load", "1"))
	}
	clk.Advance(10 * time.Minute)
	clean, other := reads(t, m, "gpu1.temp0"), reads(t, m, "gpu2.temp0")
	applied(t, m, give("gpu1.foul", "2"))
	clk.Advance(10 * time.Minute)
	if at := reads(t, m, "gpu1.temp0"); at < clean+14 {
		t.Errorf("fouled twofold a GPU is at %v C, from %v", at, clean)
	}
	if at := reads(t, m, "gpu2.temp0"); math.Abs(at-other) > 0.5 {
		t.Errorf("a clean GPU is at %v C, from %v", at, other)
	}
	for how, cleans := range map[string]machine.Command{"cleaned": give("gpu1.foul", "1"),
		"replaced": cmd(operator, machine.Replace{Component: "gpu1", Serial: "SN-2"})} {
		applied(t, m, give("gpu1.foul", "2"), cleans)
		clk.Advance(20 * time.Minute)
		if at := reads(t, m, "gpu1.temp0"); at != clean {
			t.Errorf("%s a GPU is at %v C, want %v", how, at, clean)
		}
	}
}

// Somebody who holds a signal is believed, by the readers and by the limits, and beneath the metal goes on.
func TestPhysicsHold(t *testing.T) {
	t.Run("a flow", func(t *testing.T) {
		m, clk := heated(t, "gpu-node", nil)
		loaded(t, m)
		clk.Advance(10 * time.Minute)
		own := reads(t, m, "gpu1.temp0")
		applied(t, m, hold("chassis.airflow", "10"))
		clk.Advance(10 * time.Minute)
		if at := reads(t, m, "gpu1.temp0"); at < own+5 {
			t.Errorf("with the flow held at 10 m3/min a GPU is at %v C, from %v", at, own)
		}
	})
	m, clk := heated(t, "gpu-node", nil)
	free, clkFree := heated(t, "gpu-node", nil)
	for _, m := range []*machine.Core{m, free} {
		loaded(t, m)
	}
	applied(t, m, hold("gpu1.temp0", "50"))
	clk.Advance(5 * time.Minute)
	clkFree.Advance(5 * time.Minute)
	if at := reads(t, m, "gpu1.temp0"); at != 50 {
		t.Errorf("a held temperature reads %v", at)
	}
	applied(t, m, hold("gpu1.temp0", ""))
	clk.Advance(time.Second)
	clkFree.Advance(time.Second)
	if at, want := reads(t, m, "gpu1.temp0"), reads(t, free, "gpu1.temp0"); at != want {
		t.Errorf("once let go it reads %v, want %v as if nobody had held it", at, want)
	}
	applied(t, m, hold("gpu1.temp0", "95"))
	clk.Advance(3 * time.Second)
	if at := reads(t, m, "gpu1.power"); at != 400 {
		t.Errorf("a GPU that is said to be too hot draws %v W, want its cap", at)
	}
}

// A machine is the same however its clock was moved, and goes on after a restore as it would have without.
func TestPhysicsSame(t *testing.T) {
	for name, wake := range map[string]bool{"while the capture stands": false, "awake": true} {
		t.Run(name, func(t *testing.T) {
			shown := map[string]string{"gpu1.temp0": "51.0", "gpu1.power": "123.45"}
			a, clkA := heated(t, "gpu-node", shown)
			b, clkB := heated(t, "gpu-node", shown)
			for _, m := range []*machine.Core{a, b} {
				if wake {
					loaded(t, m)
					applied(t, m, give("chassis.airflow", "20"), remove("gpu3"))
				}
			}
			clkA.Advance(10 * time.Minute)
			for range 600 {
				clkB.Advance(time.Second)
			}
			blob := saved(t, a)
			if !bytes.Equal(blob, saved(t, b)) {
				t.Error("ten minutes at once and by the second come to two machines")
			}
			c, clkC := heated(t, "gpu-node", nil)
			applied(t, c, give("gpu1.load", "0.3")) // which the restore has to undo
			clkC.Advance(10 * time.Minute)
			if err := c.Restore(bytes.NewReader(blob)); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(saved(t, c), blob) {
				t.Error("a restored machine saves another snapshot")
			}
			if wake {
				clkA.Advance(7 * time.Second)
				clkC.Advance(7 * time.Second)
			} else { // it must not take the restore for a change
				clkA.Advance(time.Hour)
				clkC.Advance(time.Hour)
			}
			if !bytes.Equal(saved(t, a), saved(t, c)) {
				t.Error("a restored machine goes on otherwise than the one that was saved")
			}
		})
	}
}

// Whether somebody gave a flow is kept: with the number that its signal starts at, a given flow passes and one that nobody gave
// is left to the fans.
func TestPhysicsGivenFlow(t *testing.T) {
	m, clk := heated(t, "gpu-node", nil)
	loaded(t, m)
	clk.Advance(10 * time.Minute)
	own := reads(t, m, "gpu1.temp0")
	applied(t, m, give("chassis.airflow", "10"))
	clk.Advance(10 * time.Minute)
	starved := reads(t, m, "gpu1.temp0")
	if starved < own+5 {
		t.Fatalf("with 10 m3/min given a GPU is at %v C, from %v", starved, own)
	}
	blob := saved(t, m)
	applied(t, m, cmd(operator, machine.SetInput{Quantity: "chassis.airflow"}))
	clk.Advance(30 * time.Minute)
	if at := reads(t, m, "gpu1.temp0"); math.Abs(at-own) > 0.5 {
		t.Errorf("with the flow taken back the GPU is at %v C, want the %v of its own fans", at, own)
	}
	mustRestore(t, m, blob)
	c, clkC := heated(t, "gpu-node", nil)
	mustRestore(t, c, blob)
	clk.Advance(10 * time.Minute)
	clkC.Advance(10 * time.Minute)
	for what, r := range map[string]machine.Machine{"the same machine": m, "another": c} {
		if at := reads(t, r, "gpu1.temp0"); at < own+5 {
			t.Errorf("after a restore the GPU of %s is at %v C: the flow given is forgotten", what, at)
		}
	}
}

// Without AC the fans stand and the parts cool, and what they were is not lost.
func TestPhysicsDark(t *testing.T) {
	m, clk := heated(t, "gpu-node", nil)
	loaded(t, m)
	clk.Advance(10 * time.Minute)
	warm := reads(t, m, "gpu1.temp0")
	feeds := func(on bool) {
		for _, f := range []string{"feed-a", "feed-b"} {
			applied(t, m, cmd(operator, machine.Feed{Feed: f, On: on}))
		}
	}
	feeds(false)
	clk.Advance(20 * time.Second)
	if v, _ := m.View().Value(statekey.Quantity("gpu1.temp0")); v.Validity == machine.Valid {
		t.Errorf("a sensor without power reads %+v", v)
	}
	parts := physicsOf(t, m).Parts
	if at := parts["gpu1"]; at >= warm || at < 30 {
		t.Errorf("a GPU is at %v C after 20 s without power, from a sensor at %v", at, warm)
	}
	clk.Advance(24 * time.Hour)
	if at := physicsOf(t, m).Parts["gpu1"]; math.Abs(at-25) > 0.5 {
		t.Errorf("after a day without power a GPU is at %v C, want the air's 25", at)
	}
	applied(t, m, give("chassis.inlet", "35"))
	clk.Advance(24 * time.Hour)
	if at := physicsOf(t, m).Parts["gpu1"]; math.Abs(at-35) > 0.5 {
		t.Errorf("a day after the room warmed to 35 C a GPU without power is at %v C", at)
	}
	applied(t, m, cmd(operator, machine.Feed{Feed: "feed-a", On: true}))
	clk.Advance(10 * time.Minute)
	if s := physicsOf(t, m).Supplies; s["psu1"] < s["psu4"]+1 {
		t.Errorf("a supply with power is at %v C, and one without at %v", s["psu1"], s["psu4"])
	}
	feeds(false)
	inletOf := func(how string, want float64, cmds ...machine.Command) {
		t.Helper()
		applied(t, m, cmds...)
		clk.Advance(12 * time.Hour)
		if at := physicsOf(t, m).Parts["gpu1"]; math.Abs(at-want) > 0.5 {
			t.Errorf("half a day after the inlet was %s, a GPU without power is at %v C, want %v", how, at, want)
		}
	}
	inletOf("held", 45, hold("chassis.inlet", "45"), give("chassis.inlet", "15"))
	inletOf("let go", 15, hold("chassis.inlet", ""))
	inletOf("taken back", 25, give("chassis.inlet", ""))
	feeds(true)
	clk.Advance(2 * time.Second)
	if at := reads(t, m, "gpu1.temp0"); at > 27 {
		t.Errorf("a GPU reads %v C as the power comes back", at)
	}
}

type physical struct {
	Parts, Supplies map[string]float64
	Dies, Speeds    map[string]float64
	Told            map[string]string
	Stands          bool
	OutOfRange      uint64
}

// physicsOf is what the snapshot of m has of its metal.
func physicsOf(t testing.TB, m *machine.Core) physical {
	t.Helper()
	var s struct{ Physics physical }
	if err := json.Unmarshal(saved(t, m), &s); err != nil {
		t.Fatal(err)
	}
	return s.Physics
}

// A part that was out comes back as warm as the air, and so does another in its place. One that is only seated again does not
// cool in no time.
func TestPhysicsPart(t *testing.T) {
	m, clk := heated(t, "gpu-node", nil)
	loaded(t, m)
	clk.Advance(10 * time.Minute)
	for _, back := range []machine.Command{putBack("gpu1"), cmd(operator, machine.Reseat{Component: "gpu1"})} {
		applied(t, m, remove("gpu1"), back) // within a second
		if at := physicsOf(t, m).Parts["gpu1"]; at != 25 {
			t.Errorf("a GPU that was out is put back at %v C, want the air's 25", at)
		}
		clk.Advance(10 * time.Minute)
	}
	warm := physicsOf(t, m).Parts["gpu1"]
	applied(t, m, cmd(operator, machine.Reseat{Component: "gpu1"}))
	if at := physicsOf(t, m).Parts["gpu1"]; at != warm {
		t.Errorf("a GPU that is seated again is at %v C, from %v", at, warm)
	}
	applied(t, m, cmd(operator, machine.Replace{Component: "gpu1", Serial: "SN-2"}))
	if at := physicsOf(t, m).Parts["gpu1"]; at != 25 {
		t.Errorf("a new GPU is at %v C, want the air's 25", at)
	}
	applied(t, m, remove("psu1"), give("chassis.inlet", "45"), putBack("psu1"))
	if at := physicsOf(t, m).Supplies["psu1"]; at != 45 {
		t.Errorf("in air that has just become 45 C, a supply that was out is put back at %v C", at)
	}
}

// What a part that comes from outside reads is no heat of the one that went.
func TestPhysicsPartReads(t *testing.T) {
	m, clk := heated(t, "gpu-node", nil)
	for _, back := range []machine.Command{putBack("gpu1"), cmd(operator, machine.Replace{Component: "gpu1", Serial: "SN-2"})} {
		loaded(t, m)
		clk.Advance(10 * time.Minute)
		if back.Act == (machine.Fault{Target: "gpu1", Name: statekey.FaultAbsent, Clear: true}) {
			applied(t, m, remove("gpu1"))
		}
		seq := m.View().Seq()
		applied(t, m, back)
		clk.Advance(time.Second)
		for _, b := range since(t, m, seq) {
			for _, c := range changes(b) {
				n, _ := strconv.ParseFloat(c.Value.Text, 64)
				if c.Key == "q:gpu1.temp0" && c.Value.Validity == machine.Valid && n > 40 {
					t.Errorf("after %T it reads %v", back.Act, n)
				}
			}
		}
		if at := reads(t, m, "gpu1.temp0"); at > 40 {
			t.Errorf("a second after %T it reads %v", back.Act, at)
		}
	}
}

// All watts that the machine draws leave it as heat or warm its parts, each second and whatever is out.
func TestPhysicsBalance(t *testing.T) {
	for name, out := range map[string][]machine.Command{
		"a fan": {remove("fan1")}, "a GPU": {remove("gpu5")}, "a supply": {remove("psu1")},
		"both":            {remove("gpu5"), remove("psu1")},
		"a broken supply": {cmd(operator, machine.Condition{Component: "psu1", Health: statekey.HealthCritical})},
		"a feed":          {cmd(operator, machine.Feed{Feed: "feed-a"})},
	} {
		t.Run(name, func(t *testing.T) {
			var dev *physics.Device
			m, clk := heated(t, "gpu-node", nil, func(p *platform.Platform) { dev = p.Physics })
			loaded(t, m)
			clk.Advance(10 * time.Minute)
			stored := func() (sum float64) {
				now := physicsOf(t, m)
				for _, p := range dev.Parts {
					sum += p.Body.Stores * now.Parts[p.Name]
				}
				for _, p := range dev.Supplies {
					sum += p.Body.Stores * now.Supplies[p.Name]
				}
				return sum
			}
			applied(t, m, out...)
			before := stored()
			for at := range 5 * 60 {
				clk.Advance(time.Second)
				now := stored()
				drawn, left := reads(t, m, "chassis.draw"), reads(t, m, "chassis.exhaust")+reads(t, m, "chassis.shed")
				if gone := drawn - left - (now - before); drawn < 5000 || math.Abs(gone) > 0.2 { // the three have one decimal
					t.Fatalf("%d s after, %.1f W of %v W are gone", at+1, gone, drawn)
				}
				before = now
			}
		})
	}
}

// What crosses the edge of a machine is told whatever has power: nothing is drawn without AC, and with the host off what the
// parts draw that hang on no host, while what is warm goes on giving its heat away. No sensor without power has a reading for
// that.
func TestPhysicsCrossing(t *testing.T) {
	for name, tc := range map[string]struct {
		edge     string   // the part whose signals tell it
		out      []string // the signals of what leaves
		off      float64  // the least that it draws with its host off
		speed    float64  // of its fans then
		feeds    []string
		unpowers bool // whether the signals go without power with the host
	}{
		"gpu-node":    {"chassis", []string{"exhaust", "shed"}, 10, 0.3, []string{"feed-a", "feed-b"}, false},
		"liquid-tray": {"host", []string{"exhaust", "shed", "heat-left", "heat-right"}, 0, 0, []string{"feed-a"}, true},
	} {
		t.Run(name, func(t *testing.T) {
			m, clk := heated(t, name, nil)
			crosses := func(signal string, silent bool) float64 {
				t.Helper()
				k := statekey.Quantity(tc.edge + "." + signal)
				v, _ := m.View().Value(k)
				if (v.Validity == machine.Unpowered) != silent {
					t.Errorf("the sensor of %s has %+v", k, v)
				}
				text := v.Text
				if silent {
					text = m.Compared().Crosses(k)
				}
				n, err := strconv.ParseFloat(text, 64)
				if err != nil {
					t.Errorf("%s is told as %+v", k, v)
				}
				return n
			}
			leaves := func(silent bool) (sum float64) {
				t.Helper()
				for _, signal := range tc.out {
					sum += crosses(signal, silent)
				}
				return sum
			}
			cools := func(least, most, speed float64, silent bool) {
				t.Helper()
				clk.Advance(10 * time.Second)
				soon := leaves(silent)
				clk.Advance(time.Minute)
				if later := leaves(silent); soon < 50 || later >= soon {
					t.Errorf("%v W leave after 10 s and %v W a minute later, want what is warm to cool", soon, later)
				}
				if at := crosses("speed", silent); math.Abs(at-speed) > 0.01 {
					t.Errorf("the fans turn at %v, want %v", at, speed)
				}
				if name == "liquid-tray" && (crosses("passes-left", silent) != 1 || crosses("passes-right", silent) != 1) {
					t.Error("its circuits pass another flow than while it is on")
				}
				clk.Advance(12 * time.Hour)
				draw, left := crosses("draw", silent), leaves(silent)
				if draw < least || draw > most || math.Abs(draw-left) > 0.3 {
					t.Errorf("in the end %v W are drawn and %v W leave, want %v to %v", draw, left, least, most)
				}
			}
			works := func() {
				t.Helper()
				applied(t, m, cmd(operator, machine.Power{Computer: "host", Op: machine.On}), give("gpu1.load", "1"),
					give("gpu2.load", "1"))
				clk.Advance(10 * time.Minute)
				if draw, left := crosses("draw", false), leaves(false); draw < 1500 || left < 1400 {
					t.Errorf("with its host on %v W are drawn and %v W leave", draw, left)
				}
			}
			works()
			applied(t, m, cmd(operator, machine.Power{Computer: "host", Op: machine.Off}))
			cools(tc.off, 30*tc.off, tc.speed, tc.unpowers)
			works()
			feeds := func(on bool) {
				for _, f := range tc.feeds {
					applied(t, m, cmd(operator, machine.Feed{Feed: f, On: on}))
				}
			}
			feeds(false)
			cools(0, 0, 0, true)
			feeds(true)
			works()
		})
	}
}

// A power-on that the machine does not do, or that is over by the next second, leaves no trace in what crosses the edge of a
// machine at rest.
func TestPhysicsCrossingOfNoPowerOn(t *testing.T) {
	draw := statekey.Quantity("host.draw")
	on, off := machine.Power{Computer: "host", Op: machine.On}, machine.Power{Computer: "host", Op: machine.Off}
	unfit := machine.SetThresholds{Signal: "gpu1.temp0", Numbers: map[string]string{statekey.UpperHysteresis: "1000"}}
	for name, tc := range map[string]struct {
		try  func(t *testing.T, m *machine.Core)
		done bool // whether the machine does it, so that only a tick puts it right
	}{
		"probed": {try: func(t *testing.T, m *machine.Core) {
			if !m.Takes(cmd(bmc, on)) {
				t.Error("the machine would take no power-on")
			}
		}},
		"declined by a hook": {try: func(t *testing.T, m *machine.Core) {
			m.Hook("bmc", &recorder{decline: func(machine.Command) bool { return true }})
			applied(t, m, cmd(bmc, on))
		}},
		"in an act whose next part is refused": {try: func(t *testing.T, m *machine.Core) {
			mustDo(t, m, cmd(operator, machine.Together{Acts: []machine.Act{on, unfit}}), machine.Refused)
		}},
		"undone": {done: true, try: func(t *testing.T, m *machine.Core) { applied(t, m, cmd(operator, on), cmd(operator, off)) }},
		"undone in one act": {done: true, try: func(t *testing.T, m *machine.Core) {
			applied(t, m, cmd(operator, machine.Together{Acts: []machine.Act{on, off}}))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			m, clk := heated(t, "liquid-tray", nil)
			applied(t, m, cmd(operator, off))
			clk.Advance(48 * time.Hour)
			was, blob := m.Compared().Crosses(draw), saved(t, m)
			tc.try(t, m)
			if !tc.done && !bytes.Equal(saved(t, m), blob) {
				t.Error("the snapshot is another at once")
			}
			for _, wait := range []time.Duration{3 * time.Second, time.Hour} {
				clk.Advance(wait)
				if is := m.Compared().Crosses(draw); was != "0.0" || is != was {
					t.Errorf("%v later the machine draws %q, want %q as before", wait, is, was)
				}
			}
		})
	}
}

// Each feed tells what it gives, 0 W once it is lost.
func TestPhysicsCrossingFeeds(t *testing.T) {
	m, clk := heated(t, "gpu-node", nil, func(p *platform.Platform) {
		for i := range p.Physics.Feeds {
			f := &p.Physics.Feeds[i]
			f.Tells = map[string]string{physics.Draw: "chassis." + f.Name}
			p.Hardware.Signals["chassis."+f.Name] = platform.Signal{From: "0.0"}
		}
	})
	given := func(what string) string {
		k := statekey.Quantity("chassis." + what)
		v, _ := m.View().Value(k)
		if v.Validity == machine.Unpowered {
			return m.Compared().Crosses(k)
		}
		return v.Text
	}
	applied(t, m, cmd(operator, machine.Feed{Feed: "feed-a"}))
	clk.Advance(2 * time.Second)
	if a, b := given("feed-a"), given("feed-b"); a != "0.0" || b != given("draw") || b < "1" {
		t.Errorf("a lost feed gives %q W and the other %q of the %s that the machine draws", a, b, given("draw"))
	}
	applied(t, m, cmd(operator, machine.Feed{Feed: "feed-b"}))
	clk.Advance(2 * time.Second)
	if a, b := given("feed-a"), given("feed-b"); a != "0.0" || b != "0.0" {
		t.Errorf("two lost feeds give %q and %q W", a, b)
	}
}

// A GPU draws less because of its limit only while that stands, so that whoever sees it throttled sees why. The two readings
// between are of the cap, which follows the limit at the next tick, and of the draw, which follows the cap at the one after. By
// the hysteresis of the hardware file a GPU with a clean sink stays throttled until its air is cooler, and one with a fouled sink
// comes back and is throttled again, a while apart.
func TestPhysicsThrottle(t *testing.T) {
	hot := statekey.Limit("gpu5.temp0", statekey.UpperCritical)
	for _, c := range []struct {
		name   string
		acts   []machine.Command
		cycles bool
	}{
		{"a fan out", []machine.Command{remove("fan1"), give("chassis.inlet", "46")}, false},
		{"a fouled sink", []machine.Command{give("gpu5.foul", "1.8"), give("chassis.inlet", "28")}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, clk := heated(t, "gpu-node", nil)
			loaded(t, m)
			applied(t, m, c.acts...)
			throttled, silent, changes, last, least := false, 0, 0, 0, 60*60
			for at := range 60 * 60 {
				clk.Advance(time.Second)
				_, stands := m.View().Value(hot)
				capped := reads(t, m, "gpu5.power") == 400
				if silent++; !capped || stands {
					silent = 0
				}
				if silent > 2 {
					t.Fatalf("a GPU at %v C draws 400 W, and no limit stands", reads(t, m, "gpu5.temp0"))
				}
				if capped != throttled {
					if changes++; changes > 1 {
						least = min(least, at-last)
					}
					throttled, last = capped, at
				}
			}
			if changes == 0 || (changes > 1) != c.cycles || least < 40 {
				t.Errorf("in an hour the GPU was throttled or let go %d times, at the closest %d s apart", changes, least)
			}
			applied(t, m, give("chassis.inlet", "25"), give("gpu5.foul", "1"), putBack("fan1"))
			clk.Advance(10 * time.Minute)
			if p, at := reads(t, m, "gpu5.power"), reads(t, m, "gpu5.temp0"); p != 700 || at > 70 {
				t.Errorf("once cool the GPU draws %v W at %v C", p, at)
			}
		})
	}
}

// A snapshot from any second of a GPU that is throttled and let go again goes on as the machine that it is of, also with parts
// out.
func TestPhysicsThrottledRestore(t *testing.T) {
	m, clk := heated(t, "gpu-node", nil)
	loaded(t, m)
	applied(t, m, give("gpu5.foul", "1.8"), give("chassis.inlet", "28"), remove("gpu3"), remove("psu1"))
	clk.Advance(10 * time.Minute)
	other, clkOther := heated(t, "gpu-node", nil)
	clkOther.Advance(10 * time.Minute)
	throttled := map[bool]int{}
	for range 150 {
		blob := saved(t, m)
		throttled[reads(t, m, "gpu5.power") == 400]++
		if err := other.Restore(bytes.NewReader(blob)); err != nil {
			t.Fatal(err)
		}
		clk.Advance(time.Second)
		clkOther.Advance(time.Second)
		if !bytes.Equal(saved(t, m), saved(t, other)) {
			t.Fatalf("restored with the GPU at %v W, a machine goes on otherwise", reads(t, m, "gpu5.power"))
		}
	}
	if throttled[true] < 20 || throttled[false] < 20 {
		t.Errorf("the GPU was throttled in %d of the seconds and not in %d", throttled[true], throttled[false])
	}
}

// A cap from outside holds beside the one of the limit, the lesser of the two, and does so from the next second on both ways.
func TestPhysicsCapped(t *testing.T) {
	m, clk := heated(t, "gpu-node", nil)
	loaded(t, m)
	draws := func(what string, want float64) {
		t.Helper()
		for range 60 {
			clk.Advance(time.Second)
		}
		if p := reads(t, m, "gpu5.power"); p != want {
			t.Errorf("%s a GPU at %v C draws %v W, want %v", what, reads(t, m, "gpu5.temp0"), p, want)
		}
	}
	capAt := func(w string) { applied(t, m, give("chassis.gpu-cap", w)) }
	draws("under its full load", 700)
	capAt("500")
	draws("capped", 500)
	applied(t, m, cmd(operator, machine.SetInput{Quantity: "chassis.gpu-cap"}))
	draws("with the cap taken back", 700)

	// So warm that a limit which had been passed would stand, but it has not been.
	applied(t, m, remove("fan1"), give("chassis.inlet", "39"))
	clk.Advance(20 * time.Minute)
	if at := reads(t, m, "gpu5.temp0"); at < 85 || at >= 90 {
		t.Fatalf("a GPU is at %v C, want it between the limit and its hysteresis", at)
	}
	capAt("600")
	clk.Advance(3 * time.Second)
	capAt("700")
	clk.Advance(3 * time.Second)
	if p := reads(t, m, "gpu5.power"); p != 700 {
		t.Errorf("a GPU at %v C that was never past its limit draws %v W once the cap is lifted", reads(t, m, "gpu5.temp0"), p)
	}

	applied(t, m, give("chassis.inlet", "70"))
	draws("past its limit", 400)
	capAt("300")
	draws("past its limit and capped", 300)
	capAt("700")
	draws("past its limit, with the cap lifted", 400)
}

// A limit that turns the host off ends the heat that passed it.
func TestPhysicsTurnOff(t *testing.T) {
	m, clk := heated(t, "gpu-node", nil, func(p *platform.Platform) {
		l := p.Hardware.Limits["gpu-hot"]
		l.UpperFatal, l.TurnsOff = limitOf("91"), map[string]string{"upper-fatal": "host"}
		p.Hardware.Limits["gpu-hot"] = l
		for i := range 8 {
			delete(p.Hardware.Signals, "gpu"+strconv.Itoa(i+1)+".cap")
			p.Hardware.Signals["gpu"+strconv.Itoa(i+1)+".cap"] = platform.Signal{From: "700"}
		}
	})
	loaded(t, m)
	applied(t, m, give("chassis.airflow", "6"))
	clk.Advance(time.Hour)
	if v, _ := m.View().Value(hostPower); v.Text != statekey.PowerOff {
		t.Fatalf("the host is %q with a GPU at %v C", v.Text, reads(t, m, "gpu5.temp0"))
	}
	if at, w := physicsOf(t, m).Parts["gpu5"], reads(t, m, "gpu5.power"); at > 40 || w != 0 {
		t.Errorf("an hour after the host went off a GPU draws %v W at %v C", w, at)
	}
}

// The hardware file says what comes of supplies that are missing: one that gives more than it is rated for is told of, and with
// none left the host goes off. Turned on again with one back it stays on, and no loss of AC nor a request for the host to be off
// is taken for that.
func TestPhysicsSupplies(t *testing.T) {
	m, clk := heated(t, "gpu-node", nil)
	wants := func(when, power string, over, none bool) {
		t.Helper()
		v := m.View()
		host, _ := v.Value(hostPower)
		_, isOver := v.Value(statekey.Limit("psu6.load", statekey.UpperCritical))
		_, isNone := v.Value(statekey.Limit("chassis.draw", statekey.LowerFatal))
		health, _ := v.Value(statekey.Region("host", statekey.HealthRegion))
		if host.Text != power || isOver != over || isNone != none || (health.Text == statekey.HealthWarning) != over {
			t.Errorf("%s: the host is %s and %s, a supply over its rating %v, no power at all %v; want %s, %v and %v", when,
				host.Text, health.Text, isOver, isNone, power, over, none)
		}
	}
	host := func(op machine.PowerOp) machine.Command {
		return cmd(operator, machine.Power{Computer: "host", Op: op})
	}
	loaded(t, m)
	clk.Advance(10 * time.Minute)
	wants("at work", statekey.PowerOn, false, false)
	applied(t, m, cmd(operator, machine.Condition{Component: "psu1", Health: statekey.HealthCritical}))
	clk.Advance(2 * time.Second)
	if broken, other := reads(t, m, "psu1.load"), reads(t, m, "psu2.load"); broken != 0 || other < 0.5 {
		t.Errorf("a broken supply gives %v of its rating and another one %v", broken, other)
	}
	applied(t, m, remove("psu1"), remove("psu2"), remove("psu3"), remove("psu4"), remove("psu5"))
	clk.Advance(10 * time.Minute)
	wants("on one supply", statekey.PowerOn, true, false)
	applied(t, m, remove("psu6"))
	clk.Advance(3 * time.Second)
	wants("on none", statekey.PowerOff, false, true)
	applied(t, m, putBack("psu6"), give("chassis.gpu-cap", "100"))
	clk.Advance(3 * time.Second)
	applied(t, m, host(machine.On))
	clk.Advance(time.Hour)
	wants("with one back", statekey.PowerOn, false, false)
	applied(t, m, host(machine.Off))
	clk.Advance(time.Hour)
	wants("turned off", statekey.PowerOff, false, false)
	applied(t, m, host(machine.On), cmd(operator, machine.Feed{Feed: "feed-a"}), cmd(operator, machine.Feed{Feed: "feed-b"}))
	clk.Advance(time.Hour)
	wants("without AC", statekey.PowerOff, false, false)
	applied(t, m, cmd(operator, machine.Feed{Feed: "feed-b", On: true}))
	wants("as AC comes back", statekey.PowerOff, false, false)
	if draw := reads(t, m, "chassis.draw"); draw < 10 {
		t.Errorf("as AC comes back %v W are drawn, want what the machine draws with its host off", draw)
	}
	applied(t, m, host(machine.On))
	clk.Advance(time.Hour)
	wants("with AC again", statekey.PowerOn, false, false)
}

// A fan that hangs on one supply, or sits in it, stands while that gives nothing, and the others turn on.
func TestPhysicsFanOfASupply(t *testing.T) {
	for _, c := range []struct {
		name  string
		turns bool // without the supply psu1
		hangs func(hw *platform.Hardware)
	}{
		{"on that supply", false, func(hw *platform.Hardware) {
			hw.Power.Sources["psu1"], hw.Power.Graph["psu1"] = platform.PowerSource{}, []string{"fan1"}
		}},
		{"in that supply", false, func(hw *platform.Hardware) {
			fan := hw.Components["fan1"]
			fan.Board = "psu1"
			hw.Components["fan1"] = fan
		}},
		{"on two", true, func(hw *platform.Hardware) {
			for _, psu := range []string{"psu1", "psu2"} {
				hw.Power.Sources[psu], hw.Power.Graph[psu] = platform.PowerSource{}, []string{"fan1"}
			}
		}},
		{"on none", true, func(*platform.Hardware) {}},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, clk := heated(t, "gpu-node", nil, func(p *platform.Platform) { c.hangs(&p.Hardware) })
			loaded(t, m)
			clk.Advance(time.Minute)
			share := reads(t, m, "psu2.load")
			wants := func(when string, gives, turns bool) {
				t.Helper()
				other := reads(t, m, "psu2.load")
				// One in a supply that is taken out is gone with it, and its speed is not read.
				speed, _ := m.View().Value(statekey.Quantity("fan1.speed"))
				if (other > share*1.1) == gives || (speed.Validity == machine.Valid && speed.Text != "0") != turns {
					t.Errorf("%s another supply gives %v of its rating, not %v, and the fan has %+v", when, other, share, speed)
				}
			}
			wants("at first", true, true)
			condition := func(health string) machine.Command {
				return cmd(operator, machine.Condition{Component: "psu1", Health: health})
			}
			for _, act := range [][2]machine.Command{{condition(statekey.HealthCritical), condition(statekey.HealthOK)},
				{remove("psu1"), putBack("psu1")}} {
				applied(t, m, act[0])
				clk.Advance(time.Minute)
				wants("broken", false, c.turns)
				applied(t, m, act[1])
				clk.Advance(time.Minute)
				wants("mended", true, true)
			}
		})
	}
}

// A start that finds no rest, or one that the equations are not meant for, is no start to stand on: the metal goes on from there.
func TestPhysicsStartRestless(t *testing.T) {
	m, clk := heated(t, "gpu-node", nil, func(p *platform.Platform) {
		p.Hardware.Signals["chassis.fans"] = platform.Signal{From: "table(chassis.hottest, 31: 0.3, 31.001: 1)"}
	})
	clk.Advance(time.Minute)
	if physicsOf(t, m).Stands {
		t.Error("a machine whose fans find no rest stands as it started")
	}
	hot, clk := heated(t, "gpu-node", nil, func(p *platform.Platform) {
		part(p, "gpu1").Body.Passes, part(p, "gpu1").Body.ToAir = 1e-6, 0
	})
	clk.Advance(time.Minute)
	if n := hot.OutOfRange(); n < 55 || n > 60 {
		t.Errorf("%d seconds are out of range of a minute from a start with a GPU that nothing cools", n)
	}
}

func TestPhysicsOutOfRange(t *testing.T) {
	m, clk := heated(t, "gpu-node", nil)
	clk.Advance(time.Minute)
	if n := m.OutOfRange(); n != 0 {
		t.Fatalf("%d seconds out of range at 25 C", n)
	}
	applied(t, m, give("chassis.inlet", "900"))
	clk.Advance(24 * time.Hour) // long after the temperatures have come to rest
	n := m.OutOfRange()
	if day := uint64(24 * 60 * 60); n < day-10 || n > day {
		t.Errorf("%d seconds of a day at 900 C are out of range", n)
	}
	c, _ := heated(t, "gpu-node", nil)
	if err := c.Restore(bytes.NewReader(saved(t, m))); err != nil {
		t.Fatal(err)
	}
	if kept := c.OutOfRange(); kept != n {
		t.Errorf("after a restore %d seconds are out of range, want %d", kept, n)
	}
}

// Physics whose numbers make no device are the platform's mistake, not a machine's to guess at.
func TestPhysicsRefused(t *testing.T) {
	_, _, err := heatedAt("gpu-node", nil, func(p *platform.Platform) { p.Physics.Parts[0].Body.Stores = 0 })
	if !errors.Is(err, machine.ErrConfig) {
		t.Errorf("New = %v, want ErrConfig", err)
	}
}

// withDies gives each GPU a die, whose sensor then warms before its sink does.
func withDies(p *platform.Platform) {
	for i := range 8 {
		part(p, "gpu"+strconv.Itoa(i+1)).Die = 25
	}
}

// curved leaves the fans to a curve of the inlet and of the GPUs, as those are that no signal of a controller tells a speed.
func curved(p *platform.Platform) {
	curve := &physics.Curve{Inlet: []physics.CurvePoint{{Temperature: 23, Speed: 0.2}, {Temperature: 41, Speed: 0.7}},
		Parts: []physics.CurvePoint{{Temperature: 35, Speed: 0.2}, {Temperature: 60, Speed: 1}}, Rises: 0.02, Falls: 0.005}
	for i := range 8 {
		curve.Of = append(curve.Of, "gpu"+strconv.Itoa(i+1))
	}
	for i := range p.Physics.Movers {
		p.Physics.Movers[i].Speed, p.Physics.Movers[i].Curve = "", curve
	}
}

func TestPhysicsDie(t *testing.T) {
	m, clk := heated(t, "gpu-node", nil, withDies)
	without, other := heated(t, "gpu-node", nil)
	loaded(t, m)
	loaded(t, without)
	clk.Advance(2 * time.Second)
	other.Advance(2 * time.Second)
	at := physicsOf(t, m)
	if die, sink := at.Dies["gpu1"], at.Parts["gpu1"]; die < sink+3 || math.Abs(reads(t, m, "gpu1.temp0")-die) > 0.05 {
		t.Errorf("two seconds into a load the sensor reads %v, the die is at %v and the sink at %v",
			reads(t, m, "gpu1.temp0"), die, sink)
	}
	if die, jumped := reads(t, m, "gpu1.temp0"), reads(t, without, "gpu1.temp0"); die > jumped-1 {
		t.Errorf("a die warms in its own time: %v C, and %v of a part without one", die, jumped)
	}
	clk.Advance(2 * time.Hour)
	other.Advance(2 * time.Hour)
	if die, rest := reads(t, m, "gpu1.temp0"), reads(t, without, "gpu1.temp0"); math.Abs(die-rest) > 0.1 {
		t.Errorf("at rest a GPU with a die reads %v C, and one without %v", die, rest)
	}
}

// A captured reading of a part with a die is that of the die, and a part from outside is cold all through.
func TestPhysicsDieStarts(t *testing.T) {
	m, _ := heated(t, "gpu-node", map[string]string{"gpu1.temp0": "51.0"}, withDies)
	if at := physicsOf(t, m); at.Dies["gpu1"] != 51 || math.Abs(at.Parts["gpu1"]-(51-0.02*70)) > 0.05 {
		t.Errorf("captured at 51 C, the die is at %v and the sink at %v", at.Dies["gpu1"], at.Parts["gpu1"])
	}
	applied(t, m, cmd(operator, machine.Replace{Component: "gpu1", Serial: "SN-2"}))
	if at := physicsOf(t, m); at.Dies["gpu1"] != 25 || at.Parts["gpu1"] != 25 {
		t.Errorf("a new GPU has a die at %v C and a sink at %v, want the air's 25", at.Dies["gpu1"], at.Parts["gpu1"])
	}
}

func TestPhysicsCurve(t *testing.T) {
	m, clk := heated(t, "gpu-node", nil, curved)
	idle := physicsOf(t, m).Speeds["fan1"]
	if idle < 0.2 || idle > 0.5 {
		t.Fatalf("at rest and idle the fans turn at %v", idle)
	}
	loaded(t, m)
	last := idle
	for range 20 {
		clk.Advance(time.Second)
		now := physicsOf(t, m).Speeds["fan1"]
		if now < last || now > last+0.02+1e-9 {
			t.Fatalf("a fan went from %v to %v in a second", last, now)
		}
		last = now
	}
	if last < idle+0.1 || reads(t, m, "fan1.speed") <= idle*12000 {
		t.Errorf("under load the fans are at %v from %v, and read %v rpm", last, idle, reads(t, m, "fan1.speed"))
	}
}

// The curve goes by what the sensor at the inlet is told, and fans on their way are no rest, also where nothing gets warmer.
func TestPhysicsFansByTheSensor(t *testing.T) {
	m, clk := heated(t, "gpu-node", nil, curved, func(p *platform.Platform) {
		p.Hardware.Signals["chassis.probe"] = platform.Signal{From: "25", Kind: "temperature", Input: true}
		p.Physics.Air.Sensor = "chassis.probe"
		for i := range p.Physics.Parts {
			p.Physics.Parts[i].Idle, p.Physics.Parts[i].Busy = 0, 0
		}
		for i := range p.Physics.Movers {
			p.Physics.Movers[i].Still, p.Physics.Movers[i].Turning = 0, 0
		}
		for i := range p.Physics.Supplies {
			p.Physics.Supplies[i].Efficiency, p.Physics.Supplies[i].Loss = nil, [3]float64{}
		}
	})
	idle := physicsOf(t, m).Speeds["fan1"]
	applied(t, m, give("chassis.probe", "41"))
	clk.Advance(time.Minute)
	if now := physicsOf(t, m); math.Abs(now.Speeds["fan1"]-0.7) > 0.021 || now.Parts["gpu1"] != 25 {
		t.Errorf("with a sensor at 41 C the fans went from %v to %v, and a GPU is at %v",
			idle, now.Speeds["fan1"], now.Parts["gpu1"])
	}
}

// A snapshot from the middle of a warm-up goes on as the run that was not stopped, dies and fans on their way included.
func TestPhysicsSnapshotWarming(t *testing.T) {
	m, clk := heated(t, "gpu-node", nil, withDies, curved)
	loaded(t, m)
	clk.Advance(15 * time.Second)
	blob := saved(t, m)
	again, other := heated(t, "gpu-node", nil, withDies, curved)
	other.Advance(15 * time.Second)
	mustRestore(t, again, blob)
	for _, after := range []time.Duration{time.Second, 30 * time.Second, 5 * time.Minute} {
		clk.Advance(after)
		other.Advance(after)
		if want, got := physicsOf(t, m), physicsOf(t, again); !reflect.DeepEqual(got, want) {
			t.Fatalf("%v on, restored it is %+v, and not stopped %+v", after, got, want)
		}
	}
}

// A snapshot has the die of every part and the speed of every fan on a curve, and of no other.
func TestPhysicsSnapshotDiesAndSpeeds(t *testing.T) {
	m, clk := heated(t, "gpu-node", nil, withDies, curved)
	loaded(t, m)
	clk.Advance(15 * time.Second)
	blob := saved(t, m)
	in := func(f func(p map[string]any)) []byte {
		return mutate(t, blob, func(s map[string]any) { f(s["physics"].(map[string]any)) })
	}
	of := func(p map[string]any, member string) map[string]any { return p[member].(map[string]any) }
	for name, bad := range map[string][]byte{
		"no dies":            in(func(p map[string]any) { delete(p, "dies") }),
		"no die of a part":   in(func(p map[string]any) { delete(of(p, "dies"), "gpu1") }),
		"a die too many":     in(func(p map[string]any) { of(p, "dies")[canary] = 20 }),
		"a die past any":     in(func(p map[string]any) { of(p, "dies")["gpu1"] = json.Number("1e13") }),
		"no speeds":          in(func(p map[string]any) { delete(p, "speeds") }),
		"no speed of a fan":  in(func(p map[string]any) { delete(of(p, "speeds"), "fan1") }),
		"a speed too many":   in(func(p map[string]any) { of(p, "speeds")[canary] = 0.5 }),
		"a speed over full":  in(func(p map[string]any) { of(p, "speeds")["fan1"] = 1.5 }),
		"a speed below 0":    in(func(p map[string]any) { of(p, "speeds")["fan1"] = -0.5 }),
		"dies that are text": in(func(p map[string]any) { p["dies"] = canary }),
		"dies twice":         bytes.Replace(blob, []byte(`"dies":{`), []byte(`"dies":{},"dies":{`), 1),
	} {
		err := m.Restore(bytes.NewReader(bad))
		if !errors.Is(err, machine.ErrSnapshot) || strings.Contains(err.Error(), canary) {
			t.Errorf("%s: Restore = %v", name, err)
		}
		if !bytes.Equal(saved(t, m), blob) {
			t.Fatalf("%s: a refused snapshot changed the machine", name)
		}
	}
	plain, _ := heated(t, "gpu-node", nil)
	was := saved(t, plain)
	if bytes.Contains(was, []byte(`"dies"`)) || bytes.Contains(was, []byte(`"speeds"`)) {
		t.Errorf("a machine without dies and curves is saved as %s", was)
	}
	for _, member := range []string{"dies", "speeds"} {
		bad := mutate(t, was, func(s map[string]any) { s["physics"].(map[string]any)[member] = map[string]any{"gpu1": 0.5} })
		if err := plain.Restore(bytes.NewReader(bad)); !errors.Is(err, machine.ErrSnapshot) {
			t.Errorf("%s of a machine that has none: Restore = %v", member, err)
		}
	}
}

// A block that names no signal is for who simulates the machine from outside: the machine starts as it would without it.
func TestPhysicsSilent(t *testing.T) {
	tree, disk := fstest.MapFS{}, os.DirFS(filepath.Join("..", "testing", "roost", "platforms", "gpu-node"))
	if err := fs.WalkDir(disk, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(disk, path)
		tree[path] = &fstest.MapFile{Data: data}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	text := string(tree["hardware.yaml"].Data)
	before, rest, ok := strings.Cut(text, "\nphysics:")
	_, after, also := strings.Cut(rest, "\nwiring:")
	if !ok || !also {
		t.Fatal("no block physics before wiring")
	}
	tree["hardware.yaml"] = &fstest.MapFile{Data: []byte(before + `
physics:
  from: invented
  air: {stops: 175, streams: {upper: {full: 30}, lower: {full: 12}}}
  movers: {"fan{1..10}": {turning: 150}}
  parts:
    "gpu{1..8}": {idle: 70, busy: 700, while: host.power, stores: 900, within: 0.02, passes: 40}
    "cpu{1..2}": {idle: 150, while: host.power, stores: 600, passes: 25}
    "nic{1..8}": {idle: 20, while: host.power, stores: 200, passes: 7}
    bmc: {idle: 10, stores: 200, passes: 7}
  supplies: {"psu{1..6}": {rated: 2700, stores: 2000, passes: 50, loss: [0, 0, 0]}}
wiring:` + after)}
	silent, err := platform.Load(tree, platform.Selection{Bundle: "b1"})
	if err != nil || silent.Physics == nil || !silent.Physics.Silent {
		t.Fatalf("the block is not a silent one: %v", err)
	}
	with, clk := heated(t, "gpu-node", nil, func(p *platform.Platform) { p.Physics = silent.Physics })
	without, other := heated(t, "gpu-node", nil, func(p *platform.Platform) { p.Physics = nil })
	clk.Advance(time.Minute)
	other.Advance(time.Minute)
	if got, want := saved(t, with), saved(t, without); !bytes.Equal(got, want) {
		t.Errorf("with a silent block the machine is\n%s\nand without one\n%s", got, want)
	}
}

// A snapshot has every part and every signal told by its name, or it is not one of this machine.
func TestPhysicsSnapshot(t *testing.T) {
	m, clk := heated(t, "gpu-node", nil)
	loaded(t, m)
	clk.Advance(time.Minute)
	applied(t, m, give("chassis.inlet", "900"))
	clk.Advance(5 * time.Second)
	applied(t, m, give("chassis.inlet", ""))
	clk.Advance(time.Hour)
	blob := saved(t, m)
	in := func(f func(p map[string]any)) []byte {
		return mutate(t, blob, func(s map[string]any) { f(s["physics"].(map[string]any)) })
	}
	of := func(p map[string]any, member string) map[string]any { return p[member].(map[string]any) }
	for name, bad := range map[string][]byte{
		"no temperature of a part":    in(func(p map[string]any) { delete(of(p, "parts"), "gpu1") }),
		"a part too many":             in(func(p map[string]any) { of(p, "parts")[canary] = 20 }),
		"a part in place of another":  in(func(p map[string]any) { delete(of(p, "parts"), "gpu1"); of(p, "parts")[canary] = 20 }),
		"a temperature past any":      in(func(p map[string]any) { of(p, "parts")["gpu1"] = json.Number("1e13") }),
		"a temperature past a float":  in(func(p map[string]any) { of(p, "parts")["gpu1"] = json.Number("1e999") }),
		"a temperature that is text":  in(func(p map[string]any) { of(p, "parts")["gpu1"] = canary }),
		"no supplies":                 in(func(p map[string]any) { delete(p, "supplies") }),
		"a signal told no number":     in(func(p map[string]any) { of(p, "told")["gpu1.temp0"] = canary }),
		"a signal that is not told":   in(func(p map[string]any) { of(p, "told")["gpu1.load"] = "1" }),
		"a word it does not have":     in(func(p map[string]any) { p[canary] = 1 }),
		"seconds that are no number":  in(func(p map[string]any) { p["outOfRange"] = true }),
		"seconds of less than none":   in(func(p map[string]any) { p["outOfRange"] = -1 }),
		"physics that are no object":  mutate(t, blob, func(s map[string]any) { s["physics"] = []any{} }),
		"a part that is there twice":  bytes.Replace(blob, []byte(`"parts":{`), []byte(`"parts":{"gpu1":20,`), 1),
		"parts that are there twice":  bytes.Replace(blob, []byte(`"parts":{`), []byte(`"parts":{},"parts":{`), 1),
		"a signal that is told twice": bytes.Replace(blob, []byte(`"told":{`), []byte(`"told":{"gpu1.temp0":"1",`), 1),
	} {
		err := m.Restore(bytes.NewReader(bad))
		if !errors.Is(err, machine.ErrSnapshot) && !errors.Is(err, machine.ErrFormat) || strings.Contains(err.Error(), canary) {
			t.Errorf("%s: Restore = %v", name, err)
		}
		if !bytes.Equal(saved(t, m), blob) {
			t.Fatalf("%s: a refused snapshot changed the machine", name)
		}
	}
	t.Run("of a machine without physics", func(t *testing.T) {
		at := reads(t, m, "gpu1.temp0")
		if err := m.Restore(bytes.NewReader(mutate(t, blob, func(s map[string]any) { delete(s, "physics") }))); err != nil {
			t.Fatal(err)
		}
		if got := reads(t, m, "gpu1.temp0"); got != at || !physicsOf(t, m).Stands {
			t.Errorf("it starts at %v C, want the %v that the snapshot reads", got, at)
		}
		if n := m.OutOfRange(); n != 0 {
			t.Errorf("%d seconds are out of range after it", n)
		}
		plain, _ := heated(t, "gpu-node", nil, func(p *platform.Platform) { p.Physics = nil })
		if err := plain.Restore(bytes.NewReader(blob)); !errors.Is(err, machine.ErrSnapshot) {
			t.Errorf("a machine without physics takes a snapshot with them: %v", err)
		}
	})
}

// Who follows the changes of a machine without power is told what crosses its edge as it starts, and as a restore brings back
// what that was, though nothing else of the signal is another.
func TestPhysicsCrossingIsTold(t *testing.T) {
	exhaust := statekey.Quantity("chassis.exhaust")
	m, clk := heated(t, "gpu-node", nil)
	loaded(t, m)
	clk.Advance(time.Minute)
	applied(t, m, cmd(operator, machine.Feed{Feed: "feed-a"}), cmd(operator, machine.Feed{Feed: "feed-b"}))
	hot, blob := m.Compared().Crosses(exhaust), saved(t, m)
	toldAfter := func(seq uint64) (last string) {
		for _, b := range since(t, m, seq) {
			if slices.ContainsFunc(b.Events, func(e machine.Event) bool { return e.Key == exhaust }) {
				last = b.Crosses[exhaust]
			}
		}
		return last
	}
	seq := m.View().Seq()
	clk.Advance(time.Hour)
	cold := m.Compared().Crosses(exhaust)
	if told := toldAfter(seq); hot == "" || hot == cold || told != cold {
		t.Errorf("the exhaust is %q, and an hour later %q and told as %q", hot, cold, told)
	}
	seq = m.View().Seq()
	mustRestore(t, m, blob)
	if is, told := m.Compared().Crosses(exhaust), toldAfter(seq); told != hot || is != hot {
		t.Errorf("restored, the exhaust is %q and told as %q, want %q", is, told, hot)
	}

	p, err := platform.Load(os.DirFS(filepath.Join("..", "testing", "roost", "platforms", "gpu-node")),
		platform.Selection{Bundle: "b1"})
	if err != nil {
		t.Fatal(err)
	}
	state := map[statekey.Key]machine.Value{nodePower: valid(statekey.ACOff), hostPower: valid(statekey.PowerOff)}
	dark, err := machine.New(machine.Config{SKU: "gpu-node", Hardware: &p.Hardware, Physics: p.Physics, State: state,
		Clock: clock.NewDriven(epoch), History: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(dark.Stop)
	if draw := dark.Compared().Crosses(statekey.Quantity("chassis.draw")); draw != "0.0" {
		t.Errorf("as it starts without AC a machine tells its draw as %q", draw)
	}
}

// A snapshot from between an act and the next second goes on with the act, and one of a machine that never had power with the air
// that it has there.
func TestPhysicsSnapshotAtOnce(t *testing.T) {
	restored := func(blob []byte, change ...func(*platform.Platform)) float64 {
		t.Helper()
		m, clk := heated(t, "gpu-node", nil, change...)
		if err := m.Restore(bytes.NewReader(blob)); err != nil {
			t.Fatal(err)
		}
		clk.Advance(12 * time.Hour)
		return physicsOf(t, m).Parts["gpu1"]
	}
	m, _ := heated(t, "gpu-node", map[string]string{"gpu1.temp0": "35.0"})
	applied(t, m, give("gpu1.load", "1"))
	if physicsOf(t, m).Stands {
		t.Error("a machine whose GPU has just come under load is saved as one that stands as it started")
	}
	if at := restored(saved(t, m)); at < 45 {
		t.Errorf("long after a restore a GPU under load is at %v C", at)
	}
	air := func(p *platform.Platform) {
		p.Hardware.Signals["chassis.inlet"] = platform.Signal{From: "on(host.power, 25, 40)"}
	}
	dark, clk := heated(t, "gpu-node", nil, air)
	applied(t, dark, cmd(operator, machine.Feed{Feed: "feed-a"}), cmd(operator, machine.Feed{Feed: "feed-b"}))
	clk.Advance(time.Second)
	again, _ := heated(t, "gpu-node", nil, air)
	if err := again.Restore(bytes.NewReader(saved(t, dark))); err != nil {
		t.Fatal(err)
	}
	if draw := again.Compared().Crosses(statekey.Quantity("chassis.draw")); draw != "0.0" {
		t.Errorf("as it is restored without AC a machine tells its draw as %q", draw)
	}
	never := bytes.Replace(saved(t, dark), []byte(`"q:chassis.inlet":{"text":"25"`), []byte(`"q:chassis.inlet":{"text":""`), 1)
	if at := restored(never, air); math.Abs(at-40) > 0.5 {
		t.Errorf("long after a restore a GPU without power is at %v C in air of 40", at)
	}
}

// Coolant that falls away warms what it cools and what comes back of it.
func TestPhysicsCoolant(t *testing.T) {
	m, clk := heated(t, "liquid-tray", nil)
	for _, g := range []string{"gpu1", "gpu2", "gpu3", "gpu4"} {
		applied(t, m, give(g+".load", "1"))
	}
	clk.Advance(10 * time.Minute)
	gpu, back := reads(t, m, "gpu1.temp0"), reads(t, m, "host.return")
	applied(t, m, give("host.flow-left", "1"))
	clk.Advance(10 * time.Minute)
	if g, b := reads(t, m, "gpu1.temp0"), reads(t, m, "host.return"); g < gpu+2 || b < back+2 || back < 36 {
		t.Errorf("with a third of the coolant a GPU is at %v C, from %v, and it comes back at %v, from %v", g, gpu, b, back)
	}
}

// FuzzRestorePhysics holds, for any bytes, that a machine with physics refuses them and stays as it is, or takes them and goes on
// with numbers.
func FuzzRestorePhysics(f *testing.F) {
	m, clk := heated(f, "liquid-tray", nil)
	f.Add(saved(f, m))
	applied(f, m, give("gpu1.load", "1"))
	clk.Advance(time.Minute)
	blob := saved(f, m)
	f.Add(blob)
	f.Add(bytes.Replace(blob, []byte(`"parts":{`), []byte(`"parts":{"gpu1":1e11,`), 1))
	f.Add(bytes.Replace(blob, []byte(`"stands":false`), []byte(`"stands":true`), 1))
	f.Fuzz(func(t *testing.T, data []byte) {
		m, clk := heated(t, "liquid-tray", nil)
		was := saved(t, m)
		if err := m.Restore(bytes.NewReader(data)); err != nil {
			if !slices.ContainsFunc(sentinels, func(e error) bool { return errors.Is(err, e) }) {
				t.Fatalf("Restore = %v", err)
			}
			if !bytes.Equal(saved(t, m), was) {
				t.Fatal("a refused snapshot changed the machine")
			}
			return
		}
		clk.Advance(3 * time.Second)
		for part, at := range physicsOf(t, m).Parts {
			if math.IsNaN(at) || math.IsInf(at, 0) {
				t.Errorf("%s is at %v C", part, at)
			}
		}
	})
}

// At rest the metal takes no step and reads what it goes by without a text made of it, however many parts there are. A tick has
// some 22 allocations of its own; 6 more leave room for the list of what was read.
func TestPhysicsAtRestAllocatesLittle(t *testing.T) {
	minute := func(gpus int, change ...func(*platform.Platform)) float64 {
		m, clk := heated(t, "gpu-node", nil, slices.Insert(change, 0, grown(gpus))...)
		loaded(t, m)
		clk.Advance(2 * time.Hour)
		return testing.AllocsPerRun(3, func() { clk.Advance(time.Minute) })
	}
	without := minute(8, func(p *platform.Platform) { p.Physics = nil })
	for _, gpus := range []int{8, 64} {
		if with := minute(gpus); with > without+60*6 {
			t.Errorf("a minute at rest of %d GPUs allocates %.0f times, and %.0f without physics", gpus, with, without)
		}
	}
}

// BenchmarkPhysics is an hour of a machine by the second, with physics that change all the time, with ones that have come to
// rest, and without.
func BenchmarkPhysics(b *testing.B) {
	for _, name := range []string{"without", "at rest", "busy"} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			m, clk := heated(b, "gpu-node", nil, func(p *platform.Platform) {
				switch name {
				case "without":
					p.Physics = nil
				case "busy":
					p.Hardware.Signals["chassis.inlet"] = platform.Signal{From: "noise(25.0, 1)"}
				}
			})
			loaded(b, m)
			clk.Advance(2 * time.Hour)
			b.ResetTimer()
			for range b.N {
				clk.Advance(time.Hour)
			}
		})
	}
}

// grown has the server with so many GPUs side by side, each a copy of its last one, and with as much more air and power.
func grown(gpus int) func(*platform.Platform) {
	return func(p *platform.Platform) {
		hw, of, last := &p.Hardware, p.Physics, *part(p, "gpu8")
		var row []physics.Place
		for i := 9; i <= gpus; i++ {
			name := "gpu" + strconv.Itoa(i)
			named := func(text string) string { return strings.ReplaceAll(text, "gpu8.", name+".") }
			hw.Components[name], hw.Statechart[name] = hw.Components["gpu8"], hw.Statechart["gpu8"]
			for id, s := range maps.Clone(hw.Signals) {
				if strings.HasPrefix(id, "gpu8.") {
					s.From = named(s.From)
					hw.Signals[named(id)] = s
				}
			}
			one := last
			one.Name, one.Load, one.Cap, one.Foul = name, named(last.Load), named(last.Cap), named(last.Foul)
			one.Tells = map[string]string{}
			for word, id := range last.Tells {
				one.Tells[word] = named(id)
			}
			row = append(row, physics.Place{Index: len(of.Parts), Share: 1 / float64(gpus-8)})
			of.Parts = append(of.Parts, one)
		}
		more := float64(gpus) / 8
		for i := range of.Air.Streams {
			of.Air.Streams[i].Full *= more
		}
		for i := range of.Supplies {
			of.Supplies[i].Rated *= more
		}
		if row != nil {
			upper := &of.Air.Streams[slices.IndexFunc(of.Air.Streams, func(s physics.Stream) bool { return s.Name == "upper" })]
			upper.Stages = slices.Insert(upper.Stages, len(upper.Stages)-1, physics.Stage{Parts: row})
		}
	}
}

// BenchmarkPhysicsBySize is a minute of a server whose load changes, by its GPUs: without an alarm, with its own, and with as
// many as a platform may have, each for all of its GPUs.
func BenchmarkPhysicsBySize(b *testing.B) {
	for _, gpus := range []int{8, 32, 128} {
		for _, alarms := range []string{"no alarm", "its alarms", "256 alarms"} {
			b.Run(fmt.Sprintf("%d GPUs/%s", gpus, alarms), func(b *testing.B) {
				m, clk := heated(b, "gpu-node", nil, grown(gpus), func(p *platform.Platform) {
					switch own := p.Hardware.Alarms; alarms {
					case "no alarm":
						p.Hardware.Alarms = nil
					case "256 alarms":
						for i := len(own); i < platform.MaxAlarms; i++ {
							own[fmt.Sprintf("alarm-%d", i)] = alarm("f:gpu{i}.absent", "gpu{i}", "warning", 0)
						}
					}
				})
				b.ReportAllocs()
				for i := 0; b.Loop(); i++ {
					applied(b, m, give("gpu1.load", strconv.Itoa(i%2)))
					clk.Advance(time.Minute)
				}
			})
		}
	}
}

// BenchmarkPartAct is a fan pulled out and put back in a server of 512 GPUs, without an alarm and with its own.
func BenchmarkPartAct(b *testing.B) {
	for _, alarms := range []string{"no alarm", "its alarms"} {
		b.Run(alarms, func(b *testing.B) {
			m, _ := heated(b, "gpu-node", nil, grown(512), func(p *platform.Platform) {
				if alarms == "no alarm" {
					p.Hardware.Alarms = nil
				}
			})
			b.ReportAllocs()
			for b.Loop() {
				applied(b, m, remove("fan1"), putBack("fan1"))
			}
		})
	}
}

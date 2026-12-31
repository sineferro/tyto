// SPDX-License-Identifier: BSD-3-Clause

package compare

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/clock"
	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/roost/program/exit"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/machine/signal"
)

// Every tree of the test roost states what its capture holds.
func TestRunEverySet(t *testing.T) {
	t.Parallel()
	var out strings.Builder
	err := Run(context.Background(), machines.Own(t), nil, &out, clock.Real())
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	for _, l := range lines {
		if !strings.HasSuffix(l, ": same") {
			t.Errorf("%q, want the set the same", l)
		}
	}
	if err != nil || len(lines) < 20 {
		t.Errorf("Run = %v with %d lines, want each set of the test roost told of", err, len(lines))
	}
}

// What a tree states is held to its capture as the first sample of its signals shows it, a draw's range by whether it
// reaches what was captured, and not what only the time moves.
func TestRunStated(t *testing.T) {
	t.Parallel()
	const (
		hardware = "platforms/relay/hardware.yaml"
		rx       = "/redfish/v1/Systems/Board_0/Processors/Accel_1/Ports/Link_0/Metrics"
	)
	// The reading of a sensor of no units, which is discrete.
	discrete := func(reading string) []machines.Change {
		return []machines.Change{
			machines.Replace("machines/relay.yaml", "ReadingType: Power, Reading: 60.5, ReadingUnits: W,", "Reading: 3,"),
			machines.Replace(hardware, "signals:\n", "signals:\n  chassis.state0: {from: \""+reading+"\"}\n"),
			machines.Replace("platforms/relay/controllers/bmc/L1.yaml", "stated:\n",
				"stated:\n  - {at: \"/redfish/v1/Chassis/1/Sensors/Power_1#/Reading\", source: \"q:chassis.state0\"}\n"),
		}
	}
	gauge := func(from, to string) []machines.Change {
		return []machines.Change{machines.Replace(hardware, `{from: "`+from+`"`, `{from: "`+to+`"`)}
	}
	for _, c := range []struct {
		name    string
		changes []machines.Change
		want    []string // the lines of the differences, none for the set the same
	}{
		{"a gauge of another value", gauge("noise(35.5, 0.75)", "36.5"),
			[]string{"/redfish/v1/Chassis/1/Sensors/CPU_1 value /Reading"}},
		{"a gauge of the value captured, in other decimals", gauge("noise(35.5, 0.75)", "35.50"), nil},
		{"a gauge that draws, from above what was captured", gauge("noise(24.5, 0.5)", "noise(26.5, 0.5)"),
			[]string{hardware + " outside /signals/chassis.inlet0/from"}},
		{"a gauge that draws, from below what was captured", gauge("noise(24.5, 0.5)", "noise(23.5, 0.9)"),
			[]string{hardware + " outside /signals/chassis.inlet0/from"}},
		{"a gauge that draws, about another value, to what was captured", gauge("noise(24.5, 0.5)", "noise(25, 0.5)"), nil},
		{"a gauge that draws, shown floored", append(gauge("noise(24.5, 0.5)", "noise(25, 0.5)"),
			machines.Replace("machines/relay.yaml", "Reading: 24.5,", "Reading: 24,"),
			machines.Replace("platforms/relay/controllers/bmc/L1.yaml", "source: \"q:chassis.inlet0\"}",
				"source: \"q:chassis.inlet0\", transform: floor}")), nil},
		{"a gauge that no capture shows, which reads one shown floored", append(gauge("noise(24.5, 0.5)", "noise(25, 0.5)"),
			machines.Replace(hardware, "signals:\n", "signals:\n  chassis.extra0: {from: \"sum(chassis.inlet0, 5)\"}\n"),
			machines.Replace("machines/relay.yaml", "Reading: 24.5,", "Reading: 24,"),
			machines.Replace("platforms/relay/controllers/bmc/L1.yaml", "source: \"q:chassis.inlet0\"}",
				"source: \"q:chassis.inlet0\", transform: floor}")), nil},
		{"a gauge that draws while the host is on", gauge("noise(24.5, 0.5)", "on(host.power, noise(24.9, 0.5), 10)"), nil},
		{"a gauge that reads one that draws, past what was captured", gauge("noise(24.5, 0.5)", "sum(cpu1.temp0, 1)"),
			[]string{hardware + " outside /signals/chassis.inlet0/from"}},
		{"a gauge that reads one that draws, to what was captured", gauge("noise(24.5, 0.5)", "sum(cpu1.temp0, -10.5)"), nil},
		{"a gauge that draws, captured at more digits than a definition holds", []machines.Change{
			machines.Replace("machines/relay.yaml", "Reading: 24.5,", "Reading: 12345678901,")},
			[]string{"/redfish/v1/Chassis/1/Sensors/Inlet value /Reading", hardware + " outside /signals/chassis.inlet0/from"}},
		{"a gauge of another value while the host is on", gauge("on(host.power, 900, 60)", "on(host.power, 910, 60)"),
			[]string{"/redfish/v1/Chassis/1/Power value /PowerControl/0/PowerConsumedWatts"}},
		{"a gauge of another value while the host is off", gauge("on(host.power, 900, 60)", "on(host.power, 900, 70)"), nil},
		{"a relayed count that is another number", gauge("counter(4096)", "100"),
			[]string{rx + " value /RXBytes"}},
		{"a relayed count of another rate", gauge("counter(4096)", "counter(1)"), nil},
		{"a discrete reading of another value", discrete("4"), []string{"/redfish/v1/Chassis/1/Sensors/Power_1 value /Reading"}},
		{"a discrete reading of the value captured", discrete("3"), nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var out strings.Builder
			err := Run(context.Background(), alone(t, "relay", c.changes...), []string{"relay/bmc/L1"}, &out, clock.Real())
			if len(c.want) == 0 {
				if err != nil || out.String() != "relay/bmc/L1: same\n" {
					t.Errorf("Run = %v, out %q; want the set the same", err, out.String())
				}
				return
			}
			var told []string
			for l := range strings.SplitSeq(out.String(), "\n") {
				l = strings.TrimSpace(l)
				if strings.Contains(l, " differences: ") {
					continue
				}
				if strings.Contains(l, " value ") || strings.Contains(l, " outside ") {
					told = append(told, l)
				}
			}
			if exit.Code(err) != int(ExitDiffers) || strings.Join(told, "\n") != strings.Join(c.want, "\n") {
				t.Errorf("Run = %v, told of %q; want the set to differ at %q", err, told, c.want)
			}
		})
	}
}

// The bundles of a tree share its signals, so a set is compared by what the tree states, and not by what the compare of the
// set before it made of that.
func TestSetsShareSignals(t *testing.T) {
	t.Parallel()
	r, err := roostdir.Open(machines.Crafted(t, machines.Replace("platforms/relay/hardware.yaml",
		`{from: "noise(24.5, 0.5)"`, `{from: "noise(26.5, 0.5)"`)))
	testkit.Must(t, err)
	defer r.Close()
	ch, err := r.Checked()
	testkit.Must(t, err)
	sets, err := setsOf(r, ch)
	testkit.Must(t, err)
	i := slices.IndexFunc(sets, func(s set) bool { return s.name == "relay/bmc/L1" })
	want := []Difference{{"platforms/relay/hardware.yaml", "/signals/chassis.inlet0/from", Outside}}
	for _, time := range []string{"first", "second"} {
		if got, err := compared(t.Context(), r, sets[i], clock.Real()); err != nil || !slices.Equal(got, want) {
			t.Errorf("the %s compare gives %v, %v; want %v", time, got, err, want)
		}
	}
}

// What the first sample moves with no signal of another value is time's, and so are the tags a controller repeats in its
// bodies: a report's refresh, and a reading captured apart from its sensor, which goes to it.
func TestRunMovedOnSample(t *testing.T) {
	t.Parallel()
	const machine, hardware = "machines/counted.yaml", "platforms/counted/hardware.yaml"
	tagged := machines.Replace(machine, "    etag: {digits: 16, quoted: true}\n",
		"    etag: {digits: 16, quoted: true, inBody: true}\n")
	refreshed := machines.Replace(machine, "RecurrenceInterval: PT10S", "RecurrenceInterval: PT1S")
	for _, c := range []struct {
		name    string
		changes []machines.Change
	}{
		{"a report refreshed", []machines.Change{tagged, refreshed}},
		{"a report entry apart from its count refreshed", []machines.Change{tagged, refreshed,
			machines.Replace(machine, `MetricValue: "73000"`, `MetricValue: "73005"`)}},
		{"a listed reading apart from its sensor", []machines.Change{tagged,
			machines.Replace(machine, "CardTemp, Reading: 40.0}", "CardTemp, Reading: 41.0}"),
			machines.Replace(hardware, `{from: "noise(40.0, 1.0)"`, `{from: "40.00"`)}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var out strings.Builder
			err := Run(context.Background(), alone(t, "counted", c.changes...), []string{"counted/bmc/L1"}, &out, clock.Real())
			if err != nil || out.String() != "counted/bmc/L1: same\n" {
				t.Errorf("Run = %v, out %q; want the set the same", err, out.String())
			}
		})
	}
}

func TestDefined(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ text, want string }{{"24.50", "24.50"}, {"24.12345678", "24.123457"}, {"", ""}} {
		if got := defined(c.text); got != c.want {
			t.Errorf("%q is defined as %q, want %q", c.text, got, c.want)
		}
	}
}

// drawings are definitions, and each with its draw at the ends of its range.
var drawings = []struct{ def, least, most string }{
	{"24.5", "24.5", "24.5"},
	{"noise(24.5, 0.5)", "sum(24.5,-0.5)", "sum(24.5,0.5)"},
	{"on(host.power, noise ( sum(a.k, on(b.power, 1, 2)) , 0.5 ), 3)",
		"on(host.power, sum( sum(a.k, on(b.power, 1, 2)) ,-0.5), 3)",
		"on(host.power, sum( sum(a.k, on(b.power, 1, 2)) ,0.5), 3)"},
	{"sum(a.noise0, 1)", "sum(a.noise0, 1)", "sum(a.noise0, 1)"},
}

func TestDrawn(t *testing.T) {
	t.Parallel()
	for _, c := range drawings {
		if least, most := drawn(c.def, "-"), drawn(c.def, ""); least != c.least || most != c.most {
			t.Errorf("%q is drawn from %q to %q, want from %q to %q", c.def, least, most, c.least, c.most)
		}
	}
}

// FuzzDrawn holds the ends of a draw to the draw: each compiles, neither draws, and what the definition reads is between
// them.
func FuzzDrawn(f *testing.F) {
	for _, c := range drawings {
		f.Add(c.def, uint64(1))
	}
	f.Add("noise(-1,-0)", uint64(1))
	f.Fuzz(func(t *testing.T, def string, seed uint64) {
		reads := func(def string) (string, bool, error) {
			g, err := signal.Compile(map[string]string{"a.x": def, "a.k": "2", "a.noise0": "3"})
			if err != nil {
				return "", false, err
			}
			texts := g.Sampler().Sample(signal.Sampling{Seed: seed, At: 5, Live: []bool{true, true, true},
				On: func(string) bool { return seed%2 == 0 }})
			_, counter := g.Zero("a.x")
			return texts[slices.Index(g.Order(), "a.x")], !counter && len(g.Moving()) > 0, nil
		}
		text, _, err := reads(def)
		if err != nil {
			t.Skip()
		}
		least, moves, err := reads(drawn(def, "-"))
		most, movesToo, errToo := reads(drawn(def, ""))
		if err != nil || errToo != nil || moves || movesToo {
			t.Fatalf("the ends of %q compile with %v and %v, and draw: %v, %v", def, err, errToo, moves, movesToo)
		}
		if !reaches(least, most, text, false) {
			t.Fatalf("%q reads %q, not from %q to %q", def, text, least, most)
		}
	})
}

func TestReaches(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, least, most, text string
		floored, want           bool
	}{
		{"the least", "24.0", "25.0", "24", false, true},
		{"the most", "24.0", "25.0", "25.00", false, true},
		{"below", "24.0", "25.0", "23.9", false, false},
		{"above", "24.0", "25.0", "25.1", false, false},
		{"an end finer than the capture shows", "24.46", "25.0", "24.5", false, true},
		{"below an end finer than the capture shows", "24.56", "25.0", "24.5", false, false},
		{"shown floored", "24.6", "24.9", "24", true, true},
		{"not shown floored", "24.6", "24.9", "24", false, false},
		{"nothing captured", "24.0", "25.0", "", false, true},
		{"no range", "", "", "24.5", false, true},
	} {
		if got := reaches(c.least, c.most, c.text, c.floored); got != c.want {
			t.Errorf("%s: from %q to %q reaches %q = %v, want %v", c.name, c.least, c.most, c.text, got, c.want)
		}
	}
}

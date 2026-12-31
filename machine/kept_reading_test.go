// SPDX-License-Identifier: BSD-3-Clause

package machine_test

import (
	"testing"
	"time"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

// keptReadings is a platform that goes on showing the temperature of a GPU that is out.
func keptReadings(t *testing.T) (*machine.Core, func(time.Duration)) {
	hw := ratedHardware()
	hw.Faults.KeptReadings = []string{"gpu*.temp0", "bay.*"}
	state := hotOn()
	state[gpuSerial] = valid("SN-0000")
	m, clk := driven(t, rigOpts{hw: hw, state: state})
	return m, clk.Advance
}

// A signal that keeps its reading has it, and all that goes by it, until its part is there again, whatever is done to the signal.
func TestKeptReading(t *testing.T) {
	const hot = "ok critical critical critical critical ok ok critical" // the host's, for the memory that is out too
	still := func(t *testing.T, m *machine.Core, when string) {
		t.Helper()
		wantValue(t, m, hotTemp, "95", when)
		wantHeld(t, m, when, "l:gpu1.temp0.upper-caution=95", "l:gpu1.temp0.upper-critical=95")
		if got := healthOf(m); got != hot {
			t.Errorf("%s: the healths are %s, want %s", when, got, hot)
		}
	}
	for name, back := range map[string]machine.Command{"put back": putBack("gpu1"),
		"replaced": cmd(operator, machine.Replace{Component: "gpu1", Serial: "SN-0001"})} {
		t.Run("until the part is "+name, func(t *testing.T) {
			m, advance := keptReadings(t)
			applied(t, m, hold("gpu1.temp0", "95"), remove("gpu1"))
			still(t, m, "pulled")
			seq := m.View().Seq()
			applied(t, m, hold("gpu1.temp0", "96"))
			advance(3 * time.Second)
			applied(t, m, hold("gpu1.temp0", ""))
			advance(3 * time.Second)
			still(t, m, "a while later")
			for _, b := range since(t, m, seq) {
				for _, c := range changes(b) {
					if c.Key == hotTemp || c.Key.Class() == statekey.LimitKey {
						t.Errorf("a part that is out changes %+v", c)
					}
				}
			}
			applied(t, m, back)
			wantValue(t, m, hotTemp, "60.5", "as the part is there")
			wantHeld(t, m, "as the part is there")
		})
	}
	t.Run("through a snapshot, on another machine", func(t *testing.T) {
		m, _ := keptReadings(t)
		applied(t, m, hold("gpu1.temp0", "95"), remove("gpu1"))
		other, advance := keptReadings(t)
		mustRestore(t, other, saved(t, m))
		advance(3 * time.Second)
		still(t, other, "restored")
	})
	t.Run("until the AC is lost, and not after it", func(t *testing.T) {
		m, advance := keptReadings(t)
		applied(t, m, hold("gpu1.temp0", "95"), remove("gpu1"), cmd(operator, machine.Feed{Feed: "feed-a"}))
		wantHeld(t, m, "without AC")
		applied(t, m, cmd(operator, machine.Feed{Feed: "feed-a", On: true}))
		advance(3 * time.Second)
		if v := read(m.View(), hotTemp)[hotTemp]; v.Validity != machine.Absent {
			t.Errorf("with AC again the part that is out reads %+v, want nothing", v)
		}
	})
}

// Only the signals that a pattern names keep a reading, and by default none.
func TestReadingNotKept(t *testing.T) {
	kept, _ := keptReadings(t)
	for _, c := range []struct {
		name string
		m    *machine.Core
		id   statekey.Key
	}{
		{"the platform says nothing", build(t, rigOpts{hw: ratedHardware(), state: hotOn()}), hotTemp},
		{"the platform names another", kept, "q:gpu1.power"},
	} {
		applied(t, c.m, hold("gpu1.temp0", "95"), remove("gpu1"))
		if v := read(c.m.View(), c.id)[c.id]; v.Validity != machine.Absent {
			t.Errorf("%s: %s reads %+v with its part out, want nothing", c.name, c.id, v)
		}
	}
}

// A limit that turns a computer off acts by the part itself, which is not there.
func TestKeptReadingTurnsNothingOff(t *testing.T) {
	m, advance := keptReadings(t)
	applied(t, m, hold("bay.temp0", "70"), remove("bay"))
	advance(3 * time.Second)
	wantHeld(t, m, "past the fatal limit", "l:bay.temp0.upper-caution=70", "l:bay.temp0.upper-fatal=70")
	if got := read(m.View(), hostPower)[hostPower]; got != valid(statekey.PowerOn) {
		t.Errorf("the host is %+v, want it on", got)
	}
}
